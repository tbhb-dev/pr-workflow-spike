// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package sli

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// SLIDef is one entry of slo.json.
type SLIDef struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"`   // latency | launch | zero | conformance
	Source     string  `json:"source"` // latency: hist | events
	Pair       string  `json:"pair"`   // hist: the stage_pair label; events: an interval name
	Metric     string  `json:"metric"` // zero: counter name
	ThresholdS float64 `json:"threshold_s"`
	Target     float64 `json:"target"`
	Mark       string  `json:"mark"` // "spike-measured n=<N>" or "measured only"
}

// Config is slo.json.
type Config struct {
	SLIs []SLIDef `json:"slis"`
}

// LoadConfig reads slo.json.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	return &c, json.Unmarshal(b, &c)
}

// Intervals defines the event-derived intervals: name -> (from stage, to stage).
var Intervals = map[string][2]string{
	"ready_to_pr_open":         {"ready", "pr_open"},
	"pr_open_to_first_verdict": {"pr_open", "first_verdict"},
	"verdict_to_merged":        {"first_verdict", "merged"},
	"merged_to_main_green":     {"merged", "main_green"},
	"ready_to_done":            {"ready", "done"},
	"pr_open_to_merged":        {"pr_open", "merged"},
	"fixforward_to_green":      {"fixforward_start", "fixforward_green"},
}

// ComparePairs are the stage pairs emitted as histograms that also have an event interval.
var ComparePairs = []string{"ready_to_pr_open", "pr_open_to_first_verdict", "verdict_to_merged", "merged_to_main_green", "ready_to_done", "fixforward_to_green"}

// Sample is one event-derived interval.
type Sample struct {
	TS  time.Time // end stage time
	Sec float64
	Key string
}

// EventDerived is the dedupe result and the intervals.
type EventDerived struct {
	Dups       []string
	Incomplete []string
	Samples    map[string][]Sample
	Groups     map[string]map[string]Event // group key -> stage -> earliest event
}

func groupKey(e Event) string {
	k := e.Kind
	if k == "" {
		k = "build"
	}
	if e.Issue > 0 {
		return fmt.Sprintf("%s#%d/%s", e.Repo, e.Issue, k)
	}
	return fmt.Sprintf("%s!pr%d/%s", e.Repo, e.PR, k)
}

// FromEvents dedupes by (repo, issue, pr, stage), keeping the earliest at_ms, and computes every interval.
func FromEvents(evs []Event) *EventDerived {
	r := &EventDerived{Samples: map[string][]Sample{}, Groups: map[string]map[string]Event{}}
	count := map[string]int{}
	for _, e := range evs { // evs is sorted by AtMS, so the first seen is the earliest
		k := groupKey(e)
		g := r.Groups[k]
		if g == nil {
			g = map[string]Event{}
			r.Groups[k] = g
		}
		count[k+"|"+e.Stage]++
		if prev, ok := g[e.Stage]; ok {
			if e.PR != 0 && prev.PR == 0 {
				prev.PR = e.PR
				g[e.Stage] = prev
			}
			continue
		}
		g[e.Stage] = e
	}
	var keys []string
	for k := range count {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if count[k] > 1 {
			r.Dups = append(r.Dups, fmt.Sprintf("DUPLICATE-EVENT: %s emitted %d times (kept the earliest)", strings.Replace(k, "|", " stage=", 1), count[k]))
		}
	}
	var gk []string
	for k := range r.Groups {
		gk = append(gk, k)
	}
	sort.Strings(gk)
	for _, k := range gk {
		g := r.Groups[k]
		for name, ft := range Intervals {
			a, aok := g[ft[0]]
			b, bok := g[ft[1]]
			if aok && bok {
				r.Samples[name] = append(r.Samples[name], Sample{TS: time.UnixMilli(b.AtMS), Sec: float64(b.AtMS-a.AtMS) / 1000, Key: k})
			}
		}
		if _, ok := g["ready"]; ok {
			if _, done := g["done"]; !done {
				if _, f := g["failed"]; !f {
					r.Incomplete = append(r.Incomplete, fmt.Sprintf("INCOMPLETE: %s has no done or failed event (stages: %s)", k, stageList(g)))
				}
			}
		}
	}
	return r
}

func stageList(g map[string]Event) string {
	order := []string{"ready", "pr_open", "first_verdict", "merged", "main_green", "done", "failed", "fixforward_start", "fixforward_green"}
	var s []string
	for _, o := range order {
		if _, ok := g[o]; ok {
			s = append(s, o)
		}
	}
	return strings.Join(s, ",")
}

// HistAgg is a histogram summed over files, instances and labels for one stage pair.
type HistAgg struct {
	Count   uint64
	Sum     float64
	Bounds  []float64
	Buckets []uint64
}

// AggHist sums the points whose stage_pair label equals pair and whose time is in [from, to).
func AggHist(pts []HistPt, pair string, from, to time.Time) *HistAgg {
	a := &HistAgg{}
	for _, p := range pts {
		if p.Attrs["stage_pair"] != pair || p.TS.Before(from) || !p.TS.Before(to) {
			continue
		}
		if a.Bounds == nil {
			a.Bounds = p.Bounds
			a.Buckets = make([]uint64, len(p.Buckets))
		}
		if len(p.Buckets) != len(a.Buckets) {
			continue // a different bucket layout; not mixed
		}
		a.Count += p.Count
		a.Sum += p.Sum
		for i, c := range p.Buckets {
			a.Buckets[i] += c
		}
	}
	return a
}

// Quantile interpolates linearly inside the bucket; the overflow bucket reports the last bound.
func (a *HistAgg) Quantile(q float64) float64 {
	if a.Count == 0 {
		return math.NaN()
	}
	rank := q * float64(a.Count)
	var cum float64
	for i, c := range a.Buckets {
		if cum+float64(c) >= rank && c > 0 {
			lo := 0.0
			if i > 0 {
				lo = a.Bounds[i-1]
			}
			if i >= len(a.Bounds) {
				return a.Bounds[len(a.Bounds)-1]
			}
			return lo + (a.Bounds[i]-lo)*(rank-cum)/float64(c)
		}
		cum += float64(c)
	}
	return a.Bounds[len(a.Bounds)-1]
}

// Within is the count in buckets whose upper bound is at or below the threshold (the nearest bound at or below it).
func (a *HistAgg) Within(th float64) uint64 {
	var n uint64
	for i, b := range a.Bounds {
		if b <= th && i < len(a.Buckets) {
			n += a.Buckets[i]
		}
	}
	return n
}

func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(math.Ceil(q*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	return s[i]
}

// Window is one burn window.
type Window struct {
	Name  string
	Dur   time.Duration
	Good  int
	Total int
	Burn  float64
}

// Row is one SLI line.
type Row struct {
	ID      string
	Kind    string
	Good    int
	Total   int
	Value   float64
	Target  float64
	Mark    string
	Budget  float64
	Windows []Window
	Status  string
}

// Windows 1h, 6h and 24h of SLO design D.
var burnWindows = []struct {
	n string
	d time.Duration
}{{"1h", time.Hour}, {"6h", 6 * time.Hour}, {"24h", 24 * time.Hour}}

func sumCtr(d *Data, name string, from, to time.Time, f func(map[string]string) bool) float64 {
	var s float64
	for _, c := range d.Ctr {
		if c.Name == name && !c.TS.Before(from) && c.TS.Before(to) && (f == nil || f(c.Attrs)) {
			s += c.Val
		}
	}
	return s
}

func (r *Row) finish() {
	if r.Total > 0 {
		r.Value = float64(r.Good) / float64(r.Total)
	}
	r.Budget = 1 - r.Target
	w := map[string]*Window{}
	for i := range r.Windows {
		x := &r.Windows[i]
		w[x.Name] = x
		if r.Target > 0 && x.Total > 0 {
			x.Burn = (1 - float64(x.Good)/float64(x.Total)) / r.Budget
		}
	}
	switch {
	case r.Kind == "zero" && strings.HasPrefix(r.Mark, "not emitted"):
		r.Status = "no data (metric not emitted)"
	case r.Kind == "zero":
		if r.Total == 0 {
			r.Status = "OK (0)"
		} else {
			r.Status = fmt.Sprintf("VIOLATION (%d)", r.Total)
		}
	case r.Total == 0:
		r.Status = "no data"
	case r.Target <= 0:
		r.Status = "measured only"
	case w["6h"].Total >= 20 && w["1h"].Total >= 6 && w["6h"].Burn >= 2.5 && w["1h"].Burn >= 2.5:
		r.Status = "FAST BURN"
	case w["24h"].Total >= 40 && w["6h"].Total >= 10 && w["24h"].Burn >= 2 && w["6h"].Burn >= 2:
		r.Status = "SLOW BURN"
	case w["24h"].Total < 40 || w["6h"].Total < 10:
		r.Status = "insufficient events"
	default:
		r.Status = "ok"
	}
}

// Report is everything the command prints.
type Report struct {
	Now      time.Time
	Rows     []Row
	Compare  []CompareRow
	Notes    []string
	Disagree []string
	Dups     []string
	Incompl  []string
	Warnings []string
	// Tolerance says how far metrics and events may differ before the reader fails; Failures lists what exceeded it.
	Tolerance    string
	LaunchEvents [2]int // started, total from the launch records
	Failures     []string
}

// Failed reports that metrics and events disagree beyond the tolerance, so the numbers cannot be trusted.
func (r *Report) Failed() bool { return len(r.Failures) > 0 }

// tolerance: counts must match exactly (cumulative points are differenced, so no slack is needed); sums may
// differ by one second per sample (the event clock is whole milliseconds, the histogram a float).
const tolerance = "counts: exact; sums: 1s per sample"

// CompareRow is one stage pair computed both ways.
type CompareRow struct {
	Pair                           string
	HistN, EvN                     int
	HistSum, EvSum                 float64
	HistP50, HistP95, EvP50, EvP95 float64
}

// Build computes the report. conformance may be nil.
func Build(d *Data, cfg *Config, conf *[2]int, now time.Time) *Report {
	rep := &Report{Now: now, Warnings: d.Warnings, Notes: d.Notes, Tolerance: tolerance}
	ev := FromEvents(d.Events)
	rep.Dups, rep.Incompl = ev.Dups, ev.Incomplete
	far := now.Add(24 * 365 * time.Hour)
	epoch := time.Unix(0, 0)

	for _, def := range cfg.SLIs {
		r := Row{ID: def.ID, Kind: def.Kind, Target: def.Target, Mark: def.Mark}
		type win struct {
			from time.Time
			name string
		}
		wins := []win{{epoch, "all"}}
		for _, bw := range burnWindows {
			wins = append(wins, win{now.Add(-bw.d), bw.n})
		}
		for _, w := range wins {
			var good, total int
			switch def.Kind {
			case "latency":
				if def.Source == "events" {
					for _, s := range ev.Samples[def.Pair] {
						if s.TS.Before(w.from) {
							continue
						}
						total++
						if s.Sec <= def.ThresholdS {
							good++
						}
					}
				} else {
					a := AggHist(d.Hist, def.Pair, w.from, far)
					total, good = int(a.Count), int(a.Within(def.ThresholdS))
				}
			case "launch":
				st := sumCtr(d, "spike_launch_total", w.from, far, func(m map[string]string) bool { return m["result"] == "started" })
				all := sumCtr(d, "spike_launch_total", w.from, far, nil)
				good, total = int(st), int(all)
			case "zero":
				total = int(sumCtr(d, def.Metric, w.from, far, nil))
			case "conformance":
				if conf != nil && w.name == "all" {
					good, total = conf[1], conf[0]
				}
			}
			if w.name == "all" {
				r.Good, r.Total = good, total
			} else {
				r.Windows = append(r.Windows, Window{Name: w.name, Good: good, Total: total})
			}
		}
		r.finish()
		if def.Kind == "conformance" && conf == nil {
			r.Status = "not computed (no conformance.json)"
		}
		rep.Rows = append(rep.Rows, r)
	}

	for _, p := range ComparePairs {
		a := AggHist(d.Hist, p, epoch, far)
		var xs []float64
		var sum float64
		for _, s := range ev.Samples[p] {
			xs = append(xs, s.Sec)
			sum += s.Sec
		}
		c := CompareRow{Pair: p, HistN: int(a.Count), EvN: len(xs), HistSum: a.Sum, EvSum: sum,
			HistP50: a.Quantile(.5), HistP95: a.Quantile(.95), EvP50: quantile(xs, .5), EvP95: quantile(xs, .95)}
		rep.Compare = append(rep.Compare, c)
		if c.HistN == 0 && c.EvN == 0 {
			continue
		}
		if c.HistN != c.EvN {
			rep.Disagree = append(rep.Disagree, fmt.Sprintf("DISAGREE: %s count histogram=%d events=%d", p, c.HistN, c.EvN))
		} else if math.Abs(c.HistSum-c.EvSum) > float64(c.EvN)*1.0 {
			m := fmt.Sprintf("DISAGREE: %s sum histogram=%.1fs events=%.1fs (tolerance %ds)", p, c.HistSum, c.EvSum, c.EvN)
			if p == "pr_open_to_first_verdict" {
				m += "; " + verdictNote
			}
			rep.Disagree = append(rep.Disagree, m)
		}
	}
	rep.Failures = append(rep.Failures, rep.Disagree...)

	// launch_success from the events: the "launch" records carry the same result label as the counter.
	var evStarted, evAll int
	for _, l := range d.Launches {
		evAll++
		if l.Result == "started" {
			evStarted++
		}
	}
	mStarted := int(sumCtr(d, "spike_launch_total", epoch, far, func(m map[string]string) bool { return m["result"] == "started" }))
	mAll := int(sumCtr(d, "spike_launch_total", epoch, far, nil))
	rep.LaunchEvents = [2]int{evStarted, evAll}
	if mAll != evAll || mStarted != evStarted {
		rep.Failures = append(rep.Failures, fmt.Sprintf("DISAGREE: launch_success metric started/total=%d/%d events=%d/%d (tolerance: exact)", mStarted, mAll, evStarted, evAll))
	}
	return rep
}

func f(x float64) string {
	if math.IsNaN(x) {
		return "-"
	}
	return fmt.Sprintf("%.1f", x)
}

// verdictNote documents F54. Both sides measure pr_open -> first verdict from the same two workflow.Now instants
// when the PR workflow has the Build's life_meta; without it the histogram starts at the PR workflow's own start
// (a later instant than the event's pr_open), so its sum is the smaller one.
const verdictNote = "histogram and event start at the same pr_open only when the PR workflow got the Build's life_meta; otherwise the histogram starts at the PR workflow start and is smaller"

// Print writes the report as text.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintf(w, "SLIs at %s\n", r.Now.UTC().Format(time.RFC3339))
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SLI\tgood/total\tvalue\ttarget\tbudget\tburn 1h\t6h\t24h\tstatus\tmark")
	for _, x := range r.Rows {
		tgt, bud := "-", "-"
		if x.Target > 0 {
			tgt, bud = fmt.Sprintf("%.2f", x.Target), fmt.Sprintf("%.2f", x.Budget)
		}
		val := "-"
		if x.Total > 0 && x.Kind != "zero" {
			val = fmt.Sprintf("%.3f", x.Value)
		}
		gt := fmt.Sprintf("%d/%d", x.Good, x.Total)
		if x.Kind == "zero" {
			gt = fmt.Sprintf("%d", x.Total)
		}
		b := []string{"-", "-", "-"}
		for i, wd := range x.Windows {
			if x.Target > 0 && wd.Total > 0 {
				b[i] = fmt.Sprintf("%.1f (n=%d)", wd.Burn, wd.Total)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", x.ID, gt, val, tgt, bud, b[0], b[1], b[2], x.Status, x.Mark)
	}
	tw.Flush()
	fmt.Fprintln(w, "\nCycle times, two ways (seconds): histograms (spike_stage_seconds) vs lifecycle events (deduped)")
	tw = tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "stage pair\thist n\tsum\tp50\tp95\tevents n\tsum\tp50\tp95")
	for _, c := range r.Compare {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n", c.Pair, c.HistN, f(c.HistSum), f(c.HistP50), f(c.HistP95), c.EvN, f(c.EvSum), f(c.EvP50), f(c.EvP95))
	}
	tw.Flush()
	fmt.Fprintf(w, "tolerance for metric vs event agreement: %s; launch_success from events: %d/%d\n", r.Tolerance, r.LaunchEvents[0], r.LaunchEvents[1])
	fmt.Fprintln(w, "(histogram quantiles are interpolated inside buckets; event quantiles are exact)")
	for _, l := range [][]string{r.Disagree, r.Failures[len(r.Disagree):], r.Dups, r.Incompl, r.Warnings, r.Notes} {
		for _, s := range l {
			fmt.Fprintln(w, s)
		}
	}
	if r.Failed() {
		fmt.Fprintln(w, "FAIL: metrics and events disagree beyond the tolerance; do not trust the numbers above")
	} else {
		fmt.Fprintln(w, "AGREE: histogram and event cycle times match for every pair with data")
	}
}

// JSON writes the report as JSON.
func (r *Report) JSON(w io.Writer) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(r)
}
