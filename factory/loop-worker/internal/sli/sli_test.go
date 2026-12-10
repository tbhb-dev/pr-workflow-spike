// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package sli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

var t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
var bounds = []float64{5, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200}

type fx struct {
	dir string
	t   *testing.T
}

func newFx(t *testing.T) *fx {
	d := t.TempDir()
	for _, s := range []string{"traces", "metrics", "logs"} {
		os.MkdirAll(filepath.Join(d, s), 0o755)
	}
	return &fx{d, t}
}

func (f *fx) write(sub, name string, b []byte, err error) {
	if err != nil {
		f.t.Fatal(err)
	}
	p := filepath.Join(f.dir, sub, name)
	old, _ := os.ReadFile(p)
	os.WriteFile(p, append(old, append(b, '\n')...), 0o644)
}

// event writes one lifecycle log record.
func (f *fx) event(issue, pr int, stage string, at time.Time) {
	ld := plog.NewLogs()
	lr := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.SetTimestamp(pcommon.NewTimestampFromTime(at))
	lr.Body().SetStr("lifecycle")
	a := lr.Attributes()
	a.PutStr("event.name", "lifecycle")
	a.PutStr("spike.repo", "org/repo")
	a.PutInt("spike.issue", int64(issue))
	a.PutInt("spike.pr", int64(pr))
	a.PutStr("spike.workflow_id", "pr/org/repo/1")
	a.PutStr("stage", stage)
	a.PutInt("at_ms", at.UnixMilli())
	a.PutStr("kind", "build")
	a.PutStr("tier", "model")
	b, err := (&plog.JSONMarshaler{}).MarshalLogs(ld)
	f.write("logs", "logs.jsonl", b, err)
}

// hist writes one delta histogram point for a stage pair holding the given values.
func (f *fx) hist(pair string, at time.Time, vals ...float64) {
	md := pmetric.NewMetrics()
	m := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("spike_stage_seconds")
	h := m.SetEmptyHistogram()
	h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	dp := h.DataPoints().AppendEmpty()
	dp.SetTimestamp(pcommon.NewTimestampFromTime(at))
	dp.Attributes().PutStr("stage_pair", pair)
	dp.Attributes().PutStr("repo", "org/repo")
	dp.ExplicitBounds().FromRaw(bounds)
	bk := make([]uint64, len(bounds)+1)
	var sum float64
	for _, v := range vals {
		sum += v
		i := 0
		for i < len(bounds) && v > bounds[i] {
			i++
		}
		bk[i]++
	}
	dp.BucketCounts().FromRaw(bk)
	dp.SetCount(uint64(len(vals)))
	dp.SetSum(sum)
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	f.write("metrics", "metrics.jsonl", b, err)
}

func (f *fx) counter(name, key, val string, at time.Time, v int64) {
	md := pmetric.NewMetrics()
	m := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName(name)
	s := m.SetEmptySum()
	s.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	dp := s.DataPoints().AppendEmpty()
	dp.SetTimestamp(pcommon.NewTimestampFromTime(at))
	dp.SetIntValue(v)
	if key != "" {
		dp.Attributes().PutStr(key, val)
	}
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	f.write("metrics", "metrics.jsonl", b, err)
}

func (f *fx) span(trace byte, id byte, parent byte, name string, start time.Time, dur time.Duration, issue, pr int, links int) {
	td := ptrace.NewTraces()
	s := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	s.SetTraceID(pcommon.TraceID{trace})
	s.SetSpanID(pcommon.SpanID{id})
	if parent != 0 {
		s.SetParentSpanID(pcommon.SpanID{parent})
	}
	s.SetName(name)
	s.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
	s.SetEndTimestamp(pcommon.NewTimestampFromTime(start.Add(dur)))
	s.Attributes().PutStr("spike.repo", "org/repo")
	s.Attributes().PutInt("spike.issue", int64(issue))
	s.Attributes().PutInt("spike.pr", int64(pr))
	for i := 0; i < links; i++ {
		l := s.Links().AppendEmpty()
		l.SetTraceID(pcommon.TraceID{99})
		l.SetSpanID(pcommon.SpanID{byte(i + 1)})
	}
	b, err := (&ptrace.JSONMarshaler{}).MarshalTraces(td)
	f.write("traces", "traces.jsonl", b, err)
}

// life writes a full lifecycle for one issue: pr_open after 60s, verdict after 120s more, merge 100s, main green 200s, done at once.
func (f *fx) life(issue int, start time.Time) {
	f.event(issue, 0, "ready", start)
	f.event(issue, 100+issue, "pr_open", start.Add(60*time.Second))
	f.event(issue, 100+issue, "first_verdict", start.Add(180*time.Second))
	f.event(issue, 100+issue, "merged", start.Add(280*time.Second))
	f.event(issue, 100+issue, "main_green", start.Add(480*time.Second))
	f.event(issue, 100+issue, "done", start.Add(480*time.Second))
}

func (f *fx) agreeingHists(at time.Time, n int) {
	for i := 0; i < n; i++ {
		f.hist("ready_to_pr_open", at, 60)
		f.hist("pr_open_to_first_verdict", at, 120)
		f.hist("verdict_to_merged", at, 100)
		f.hist("merged_to_main_green", at, 200)
		f.hist("ready_to_done", at, 480)
	}
}

func cfg() *Config {
	return &Config{SLIs: []SLIDef{
		{ID: "ready_to_pr_open", Kind: "latency", Source: "hist", Pair: "ready_to_pr_open", ThresholdS: 300, Target: 0.9, Mark: "x"},
		{ID: "pr_open_to_merged", Kind: "latency", Source: "events", Pair: "pr_open_to_merged", ThresholdS: 600, Target: 0.9},
		{ID: "duplicate_starts", Kind: "zero", Metric: "spike_duplicate_start_total"},
		{ID: "launch_success", Kind: "launch"},
		{ID: "conformance", Kind: "conformance"},
	}}
}

func report(f *fx, now time.Time) (*Report, string) {
	d := Load(f.dir, 0, now)
	r := Build(d, cfg(), nil, now)
	var b bytes.Buffer
	r.Print(&b)
	return r, b.String()
}

func TestAgreeAndInt64Strings(t *testing.T) {
	f := newFx(t)
	for i := 1; i <= 3; i++ {
		f.life(i, t0.Add(time.Duration(i)*time.Minute))
	}
	f.agreeingHists(t0.Add(20*time.Minute), 1) // one point per pair holding... see below
	r, out := report(f, t0.Add(time.Hour))
	// each pair got 1 histogram sample (n=1) but 3 events: that is a disagreement on count
	if len(r.Disagree) == 0 {
		t.Fatalf("want disagreement:\n%s", out)
	}
	f2 := newFx(t)
	for i := 1; i <= 3; i++ {
		f2.life(i, t0.Add(time.Duration(i)*time.Minute))
	}
	f2.agreeingHists(t0.Add(20*time.Minute), 3)
	r, out = report(f2, t0.Add(time.Hour))
	if len(r.Disagree) != 0 || !strings.Contains(out, "AGREE") {
		t.Fatalf("want agreement:\n%s", out)
	}
}

func TestDisagreeOnSum(t *testing.T) {
	f := newFx(t)
	f.life(1, t0)
	for _, p := range []string{"ready_to_pr_open", "pr_open_to_first_verdict", "verdict_to_merged", "merged_to_main_green", "ready_to_done"} {
		f.hist(p, t0.Add(10*time.Minute), 61) // events say 60,120,100,200,480
	}
	_, out := report(f, t0.Add(time.Hour))
	if !strings.Contains(out, "DISAGREE:") {
		t.Fatalf("want DISAGREE:\n%s", out)
	}
}

func TestDuplicateEventF50(t *testing.T) {
	f := newFx(t)
	f.life(1, t0)
	f.event(1, 101, "merged", t0.Add(281*time.Second)) // post-merge restart emits merged again
	f.event(1, 101, "main_green", t0.Add(482*time.Second))
	r, out := report(f, t0.Add(time.Hour))
	if len(r.Dups) != 2 || !strings.Contains(out, "DUPLICATE-EVENT:") {
		t.Fatalf("dups=%v\n%s", r.Dups, out)
	}
	ev := FromEvents(Load(f.dir, 0, t0).Events)
	if got := ev.Samples["merged_to_main_green"][0].Sec; got != 200 {
		t.Fatalf("earliest not kept: %v", got)
	}
}

func TestEmptyDir(t *testing.T) {
	f := newFx(t)
	_, out := report(f, t0)
	if !strings.Contains(out, "no data") || !strings.Contains(out, "not computed") {
		t.Fatalf("\n%s", out)
	}
	if d := Load(filepath.Join(f.dir, "missing"), 0, t0); d.Files != 0 {
		t.Fatal("files from a missing dir")
	}
}

func TestMinCountSuppression(t *testing.T) {
	f := newFx(t)
	for i := 0; i < 3; i++ {
		f.hist("ready_to_pr_open", t0.Add(50*time.Minute), 400) // all three bad
	}
	r, out := report(f, t0.Add(time.Hour))
	row := r.Rows[0]
	if row.Status != "insufficient events" || row.Windows[0].Burn < 2.5 {
		t.Fatalf("status %q burn %v\n%s", row.Status, row.Windows, out)
	}
	// enough events: 30 bad in the last hour => fast burn
	for i := 0; i < 30; i++ {
		f.hist("ready_to_pr_open", t0.Add(55*time.Minute), 400)
	}
	r, _ = report(f, t0.Add(time.Hour))
	if r.Rows[0].Status != "FAST BURN" {
		t.Fatalf("status %q", r.Rows[0].Status)
	}
}

func TestZeroAndLaunch(t *testing.T) {
	f := newFx(t)
	f.counter("spike_duplicate_start_total", "kind", "Build", t0, 1)
	f.counter("spike_launch_total", "result", "started", t0, 3)
	f.counter("spike_launch_total", "result", "refused", t0, 1)
	r, _ := report(f, t0.Add(time.Minute))
	if !strings.HasPrefix(r.Rows[2].Status, "VIOLATION") {
		t.Fatalf("%q", r.Rows[2].Status)
	}
	if r.Rows[3].Good != 3 || r.Rows[3].Total != 4 {
		t.Fatalf("%+v", r.Rows[3])
	}
}

func TestRuleTarget(t *testing.T) {
	if _, ok := RuleTarget(1.0, 3); ok {
		t.Fatal("n=3 must be measured only")
	}
	if got, ok := RuleTarget(0.9, 150); !ok || got != 0.85 {
		t.Fatalf("got %v %v, want 0.85", got, ok)
	}
	if got, _ := RuleTarget(0.996, 1760); got != 0.97 { // the cap p-0.02 binds? 0.996-0.0030*2=0.990; cap 0.976 -> 0.97
		t.Fatalf("got %v", got)
	}
	if !strings.Contains(SuggestLine("n", 3, 3), "measured only") {
		t.Fatal(SuggestLine("n", 3, 3))
	}
}

func TestLifecycleAndTraces(t *testing.T) {
	f := newFx(t)
	f.life(1, t0)
	f.span(1, 1, 0, "RunWorkflow:PR", t0, 8*time.Minute, 1, 101, 0)
	f.span(1, 2, 1, "RunActivity:ReadPR", t0.Add(time.Second), time.Second, 1, 101, 0)
	f.span(2, 1, 0, "run", t0.Add(time.Minute), time.Minute, 0, 101, 1)
	d := Load(f.dir, 0, t0.Add(time.Hour))
	var b bytes.Buffer
	PrintLifecycle(&b, d)
	if !strings.Contains(b.String(), "org/repo#1/build") || strings.Contains(b.String(), "NO-SPANS") || !strings.Contains(b.String(), "3 (2)") {
		t.Fatalf("\n%s", b.String())
	}
	b.Reset()
	PrintTraces(&b, d)
	if !strings.Contains(b.String(), "2 traces, 3 spans") || !strings.Contains(b.String(), "RunWorkflow:PR") {
		t.Fatalf("\n%s", b.String())
	}
}

// cumCounter writes one cumulative counter point of a series that started at start.
func (f *fx) cumCounter(name, result string, start, at time.Time, v int64) {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.instance.id", "w1")
	m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName(name)
	s := m.SetEmptySum()
	s.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	dp := s.DataPoints().AppendEmpty()
	dp.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
	dp.SetTimestamp(pcommon.NewTimestampFromTime(at))
	dp.SetIntValue(v)
	dp.Attributes().PutStr("result", result)
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	f.write("metrics", "metrics.jsonl", b, err)
}

func (f *fx) cumHist(pair string, start, at time.Time, count uint64, sum float64) {
	md := pmetric.NewMetrics()
	m := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("spike_stage_seconds")
	h := m.SetEmptyHistogram()
	h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	dp := h.DataPoints().AppendEmpty()
	dp.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
	dp.SetTimestamp(pcommon.NewTimestampFromTime(at))
	dp.Attributes().PutStr("stage_pair", pair)
	dp.ExplicitBounds().FromRaw(bounds)
	bk := make([]uint64, len(bounds)+1)
	bk[3] = count // every sample in (30,60]
	dp.BucketCounts().FromRaw(bk)
	dp.SetCount(count)
	dp.SetSum(sum)
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	f.write("metrics", "metrics.jsonl", b, err)
}

func (f *fx) launchEvent(result string, at time.Time) {
	f.event(0, 0, "launch", at)
	// event() writes no result attribute; add it by rewriting the last record.
	p := filepath.Join(f.dir, "logs", "logs.jsonl")
	b, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	last := lines[len(lines)-1]
	lines[len(lines)-1] = strings.Replace(last, `"attributes":[`, `"attributes":[{"key":"result","value":{"stringValue":"`+result+`"}},`, 1)
	os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func TestCumulativeCountersAreDifferenced(t *testing.T) {
	f := newFx(t)
	s1, s2 := t0, t0.Add(30*time.Minute) // a restart at s2 resets the counter
	for i, v := range []int64{3, 5, 9} {
		f.cumCounter("spike_launch_total", "started", s1, t0.Add(time.Duration(i+1)*time.Minute), v)
	}
	f.cumCounter("spike_launch_total", "started", s2, s2.Add(time.Minute), 2)
	f.cumCounter("spike_launch_total", "failed", s1, t0.Add(time.Minute), 1)
	f.cumCounter("spike_launch_total", "failed", s1, t0.Add(2*time.Minute), 1) // unchanged: adds nothing
	d := Load(f.dir, 0, t0.Add(time.Hour))
	got := map[string]float64{}
	for _, c := range d.Ctr {
		got[c.Attrs["result"]] += c.Val
	}
	if got["started"] != 11 || got["failed"] != 1 {
		t.Fatalf("started=%v failed=%v, want 11 and 1 (not the cumulative sums)", got["started"], got["failed"])
	}
	for _, w := range d.Warnings {
		if strings.Contains(w, "over-stated") {
			t.Fatalf("stale warning: %s", w)
		}
	}
	// A --since window drops old deltas but never counts a series' history as new.
	d = Load(f.dir, 90*time.Second, t0.Add(3*time.Minute+30*time.Second))
	var n float64
	for _, c := range d.Ctr {
		if c.Attrs["result"] == "started" {
			n += c.Val
		}
	}
	if n != 8 { // the 3 -> 5 and 5 -> 9 steps (2+4) and the post-restart 2; the first 3 is outside the window
		t.Fatalf("windowed started=%v, want 8", n)
	}
}

func TestCumulativeHistogramDifferenced(t *testing.T) {
	f := newFx(t)
	f.cumHist("ready_to_done", t0, t0.Add(time.Minute), 1, 40)
	f.cumHist("ready_to_done", t0, t0.Add(2*time.Minute), 3, 130)
	f.cumHist("ready_to_done", t0, t0.Add(3*time.Minute), 3, 130)
	d := Load(f.dir, 0, t0.Add(time.Hour))
	a := AggHist(d.Hist, "ready_to_done", time.Unix(0, 0), t0.Add(24*time.Hour))
	if a.Count != 3 || a.Sum != 130 || a.Buckets[3] != 3 {
		t.Fatalf("count=%d sum=%v buckets=%v, want 3, 130", a.Count, a.Sum, a.Buckets)
	}
}

func TestLaunchMetricsAndEventsMustAgree(t *testing.T) {
	f := newFx(t)
	f.cumCounter("spike_launch_total", "started", t0, t0.Add(time.Minute), 2)
	f.cumCounter("spike_launch_total", "started", t0, t0.Add(2*time.Minute), 3)
	f.cumCounter("spike_launch_total", "failed", t0, t0.Add(2*time.Minute), 1)
	for i := 0; i < 3; i++ {
		f.launchEvent("started", t0.Add(time.Duration(i)*time.Minute))
	}
	f.launchEvent("failed", t0.Add(4*time.Minute))
	r, out := report(f, t0.Add(time.Hour))
	if r.Failed() || !strings.Contains(out, "tolerance") || !strings.Contains(out, "3/4") {
		t.Fatalf("want agreement with the tolerance printed:\n%s", out)
	}
	f.launchEvent("started", t0.Add(5*time.Minute)) // an event the metric never counted
	r, out = report(f, t0.Add(time.Hour))
	if !r.Failed() || !strings.Contains(out, "FAIL") || !strings.Contains(out, "launch_success") {
		t.Fatalf("want failure:\n%s", out)
	}
}
