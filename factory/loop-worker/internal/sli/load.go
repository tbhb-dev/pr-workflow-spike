// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package sli reads the collector's file exports (OTLP JSON lines) and computes the PR workflow's SLIs.
package sli

import (
	"bufio"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// HistPt is one histogram data point (delta temporality).
type HistPt struct {
	TS      time.Time
	Attrs   map[string]string
	Count   uint64
	Sum     float64
	Bounds  []float64
	Buckets []uint64
}

// CtrPt is one counter data point (delta).
type CtrPt struct {
	TS    time.Time
	Name  string
	Attrs map[string]string
	Val   float64
}

// Event is one lifecycle log record.
type Event struct {
	TS                         time.Time
	AtMS                       int64
	Repo, Stage, Kind, Tier    string
	Issue, PR                  int
	WorkflowID, RunID, HeadSHA string
	TraceID                    string
}

// series identifies one cumulative time series: resource, metric, attributes and start time. A new start time
// is a new series (the process restarted), so its first point counts in full.
func seriesKey(res pcommon.Map, name string, a map[string]string, start time.Time) string {
	var kv []string
	res.Range(func(k string, v pcommon.Value) bool { kv = append(kv, "r:"+k+"="+v.AsString()); return true })
	for k, v := range a {
		kv = append(kv, k+"="+v)
	}
	sort.Strings(kv)
	return name + "|" + strings.Join(kv, ",") + "|" + strconv.FormatInt(start.UnixNano(), 10)
}

// uncumulateCtr turns cumulative counter points into deltas per series, ordered by time. A value below the
// previous one in the same series is a counter reset: the new value is the whole delta.
func uncumulateCtr(pts []cumCtr) []CtrPt {
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].TS.Before(pts[j].TS) })
	prev := map[string]float64{}
	var out []CtrPt
	for _, p := range pts {
		v := p.Val
		if last, ok := prev[p.key]; ok {
			if p.Val >= last {
				v = p.Val - last
			}
		}
		prev[p.key] = p.Val
		out = append(out, CtrPt{TS: p.TS, Name: p.Name, Attrs: p.Attrs, Val: v})
	}
	return out
}

type cumCtr struct {
	CtrPt
	key string
}

type cumHist struct {
	HistPt
	key string
}

// uncumulateHist is uncumulateCtr for histograms; a lower count, a lower bucket or other bounds is a reset.
func uncumulateHist(pts []cumHist) []HistPt {
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].TS.Before(pts[j].TS) })
	prev := map[string]HistPt{}
	var out []HistPt
	for _, p := range pts {
		d := p.HistPt
		if last, ok := prev[p.key]; ok && len(last.Buckets) == len(p.Buckets) && p.Count >= last.Count && p.Sum >= last.Sum {
			ok := true
			b := make([]uint64, len(p.Buckets))
			for i := range b {
				if p.Buckets[i] < last.Buckets[i] {
					ok = false
					break
				}
				b[i] = p.Buckets[i] - last.Buckets[i]
			}
			if ok {
				d.Count, d.Sum, d.Buckets = p.Count-last.Count, p.Sum-last.Sum, b
			}
		}
		prev[p.key] = p.HistPt
		out = append(out, d)
	}
	return out
}

// Launch is one "launch" lifecycle record: the event-side twin of spike_launch_total.
type Launch struct {
	TS     time.Time
	Result string
}

// SpanRec is one span, reduced to what the reader needs.
type SpanRec struct {
	TraceID, SpanID, Parent, Name string
	Start, End                    time.Time
	Links, Bytes                  int
	Attrs                         map[string]string
}

// Data is everything read from a directory.
type Data struct {
	Hist     []HistPt
	Ctr      []CtrPt
	Events   []Event
	Launches []Launch
	Spans    []SpanRec
	Files    int
	BadLines int
	Warnings []string
	Notes    []string
}

func attrs(m pcommon.Map) map[string]string {
	out := map[string]string{}
	m.Range(func(k string, v pcommon.Value) bool { out[k] = v.AsString(); return true })
	return out
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// forLines calls fn for every non-empty line of every .jsonl or .jsonl.gz file under dir/sub.
func forLines(dir, sub string, d *Data, fn func([]byte) error) {
	root := filepath.Join(dir, sub)
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.Contains(e.Name(), ".jsonl") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		var r io.Reader = f
		if strings.HasSuffix(p, ".gz") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				d.BadLines++
				return nil
			}
			defer gz.Close()
			r = gz
		}
		d.Files++
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 256<<20)
		for sc.Scan() {
			b := sc.Bytes()
			if len(strings.TrimSpace(string(b))) == 0 {
				continue
			}
			if fn(b) != nil {
				d.BadLines++
			}
		}
		return nil
	})
}

// Load reads dir/{traces,metrics,logs}. Points older than now-since are dropped (since 0 keeps everything).
func Load(dir string, since time.Duration, now time.Time) *Data {
	d := &Data{}
	keep := func(t time.Time) bool { return since <= 0 || !t.Before(now.Add(-since)) }

	var mu pmetric.JSONUnmarshaler
	var cc []cumCtr
	var ch []cumHist
	forLines(dir, "metrics", d, func(b []byte) error {
		md, err := mu.UnmarshalMetrics(b)
		if err != nil {
			return err
		}
		rms := md.ResourceMetrics()
		for i := 0; i < rms.Len(); i++ {
			res := rms.At(i).Resource().Attributes()
			sms := rms.At(i).ScopeMetrics()
			for j := 0; j < sms.Len(); j++ {
				ms := sms.At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					m := ms.At(k)
					if !strings.HasPrefix(m.Name(), "spike_") {
						continue
					}
					switch m.Type() {
					case pmetric.MetricTypeSum:
						cum := m.Sum().AggregationTemporality() == pmetric.AggregationTemporalityCumulative
						dps := m.Sum().DataPoints()
						for x := 0; x < dps.Len(); x++ {
							dp := dps.At(x)
							ts := dp.Timestamp().AsTime()
							v := dp.DoubleValue()
							if dp.ValueType() == pmetric.NumberDataPointValueTypeInt {
								v = float64(dp.IntValue())
							}
							pt := CtrPt{TS: ts, Name: m.Name(), Attrs: attrs(dp.Attributes()), Val: v}
							if cum {
								cc = append(cc, cumCtr{pt, seriesKey(res, m.Name(), pt.Attrs, dp.StartTimestamp().AsTime())})
							} else {
								d.Ctr = append(d.Ctr, pt)
							}
						}
					case pmetric.MetricTypeHistogram:
						cum := m.Histogram().AggregationTemporality() == pmetric.AggregationTemporalityCumulative
						dps := m.Histogram().DataPoints()
						for x := 0; x < dps.Len(); x++ {
							dp := dps.At(x)
							pt := HistPt{TS: dp.Timestamp().AsTime(), Attrs: attrs(dp.Attributes()), Count: dp.Count(), Sum: dp.Sum(),
								Bounds: dp.ExplicitBounds().AsRaw(), Buckets: dp.BucketCounts().AsRaw()}
							if cum {
								ch = append(ch, cumHist{pt, seriesKey(res, m.Name(), pt.Attrs, dp.StartTimestamp().AsTime())})
							} else {
								d.Hist = append(d.Hist, pt)
							}
						}
					}
				}
			}
		}
		return nil
	})
	// Cumulative points are differenced over the whole file set first, so a --since window never counts a
	// series' whole history as new.
	d.Ctr = append(d.Ctr, uncumulateCtr(cc)...)
	d.Hist = append(d.Hist, uncumulateHist(ch)...)
	if len(cc)+len(ch) > 0 {
		d.Notes = append(d.Notes, "cumulative points differenced per series (name, attributes, start time; a drop is a reset)")
	}
	d.Ctr = slices.DeleteFunc(d.Ctr, func(c CtrPt) bool { return !keep(c.TS) })
	d.Hist = slices.DeleteFunc(d.Hist, func(h HistPt) bool { return !keep(h.TS) })

	var lu plog.JSONUnmarshaler
	forLines(dir, "logs", d, func(b []byte) error {
		ld, err := lu.UnmarshalLogs(b)
		if err != nil {
			return err
		}
		rls := ld.ResourceLogs()
		for i := 0; i < rls.Len(); i++ {
			sls := rls.At(i).ScopeLogs()
			for j := 0; j < sls.Len(); j++ {
				lrs := sls.At(j).LogRecords()
				for k := 0; k < lrs.Len(); k++ {
					lr := lrs.At(k)
					a := attrs(lr.Attributes())
					if lr.Body().AsString() != "lifecycle" && a["event.name"] != "lifecycle" {
						continue
					}
					ts := lr.Timestamp().AsTime()
					if lr.Timestamp() == 0 {
						ts = lr.ObservedTimestamp().AsTime()
					}
					if !keep(ts) {
						continue
					}
					at, _ := strconv.ParseInt(a["at_ms"], 10, 64)
					if at == 0 {
						at = ts.UnixMilli()
					}
					if a["stage"] == "launch" {
						d.Launches = append(d.Launches, Launch{TS: ts, Result: a["result"]})
						continue
					}
					d.Events = append(d.Events, Event{TS: ts, AtMS: at, Repo: a["spike.repo"], Issue: atoi(a["spike.issue"]), PR: atoi(a["spike.pr"]),
						Stage: a["stage"], Kind: a["kind"], Tier: a["tier"], WorkflowID: a["spike.workflow_id"], RunID: a["spike.run_id"],
						HeadSHA: a["spike.head_sha"], TraceID: lr.TraceID().String()})
				}
			}
		}
		return nil
	})

	var tu ptrace.JSONUnmarshaler
	var tm ptrace.JSONMarshaler
	forLines(dir, "traces", d, func(b []byte) error {
		td, err := tu.UnmarshalTraces(b)
		if err != nil {
			return err
		}
		rss := td.ResourceSpans()
		for i := 0; i < rss.Len(); i++ {
			sss := rss.At(i).ScopeSpans()
			for j := 0; j < sss.Len(); j++ {
				sp := sss.At(j).Spans()
				for k := 0; k < sp.Len(); k++ {
					s := sp.At(k)
					if !keep(s.StartTimestamp().AsTime()) {
						continue
					}
					one := ptrace.NewTraces()
					s.CopyTo(one.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty())
					jb, _ := tm.MarshalTraces(one)
					d.Spans = append(d.Spans, SpanRec{TraceID: s.TraceID().String(), SpanID: s.SpanID().String(), Parent: s.ParentSpanID().String(),
						Name: s.Name(), Start: s.StartTimestamp().AsTime(), End: s.EndTimestamp().AsTime(), Links: s.Links().Len(),
						Bytes: len(jb), Attrs: attrs(s.Attributes())})
				}
			}
		}
		return nil
	})
	sort.Slice(d.Events, func(i, j int) bool { return d.Events[i].AtMS < d.Events[j].AtMS })
	return d
}
