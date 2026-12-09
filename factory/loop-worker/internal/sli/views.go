// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package sli

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

var stageOrder = []string{"ready", "pr_open", "first_verdict", "merged", "main_green", "done", "failed", "fixforward_start", "fixforward_green"}

// PrintLifecycle rebuilds the per-PR lifecycle from the log records alone, then checks it against the spans'
// correlation attributes (spike.issue, spike.pr, spike.workflow_id).
func PrintLifecycle(w io.Writer, d *Data) {
	ev := FromEvents(d.Events)
	traces := map[string]map[string]bool{}
	wfs := map[string]map[string]bool{}
	for _, e := range d.Events {
		k := groupKey(e)
		if traces[k] == nil {
			traces[k], wfs[k] = map[string]bool{}, map[string]bool{}
		}
		if e.TraceID != "" && strings.Trim(e.TraceID, "0") != "" {
			traces[k][e.TraceID] = true
		}
		if e.WorkflowID != "" {
			wfs[k][e.WorkflowID] = true
		}
	}
	// spans keyed the same way: by issue when present, else by PR number mapped through the events.
	prToKey := map[string]string{}
	for k, g := range ev.Groups {
		for _, e := range g {
			if e.PR > 0 {
				prToKey[fmt.Sprintf("%s/%d", e.Repo, e.PR)] = k
			}
		}
	}
	spanN := map[string]int{}
	spanTr := map[string]map[string]bool{}
	for _, s := range d.Spans {
		repo, is, pr := s.Attrs["spike.repo"], atoi(s.Attrs["spike.issue"]), atoi(s.Attrs["spike.pr"])
		var k string
		switch {
		case is > 0:
			k = groupKey(Event{Repo: repo, Issue: is, Kind: "build"})
		case pr > 0:
			k = prToKey[fmt.Sprintf("%s/%d", repo, pr)]
		}
		if k == "" {
			continue
		}
		spanN[k]++
		if spanTr[k] == nil {
			spanTr[k] = map[string]bool{}
		}
		spanTr[k][s.TraceID] = true
	}
	var keys []string
	for k := range ev.Groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "key\tPR\tstages (time, +seconds since previous)\tworkflow ids\tlog trace ids\tspans (traces) by keys")
	for _, k := range keys {
		g := ev.Groups[k]
		var parts []string
		var prev int64
		pr := 0
		for _, s := range stageOrder {
			e, ok := g[s]
			if !ok {
				continue
			}
			if e.PR > 0 {
				pr = e.PR
			}
			delta := ""
			if prev != 0 {
				delta = fmt.Sprintf(" +%.0fs", float64(e.AtMS-prev)/1000)
			}
			prev = e.AtMS
			parts = append(parts, fmt.Sprintf("%s@%s%s", s, time.UnixMilli(e.AtMS).UTC().Format("15:04:05"), delta))
		}
		var wl []string
		for x := range wfs[k] {
			wl = append(wl, x)
		}
		sort.Strings(wl)
		sp := "NO-SPANS"
		if spanN[k] > 0 {
			sp = fmt.Sprintf("%d (%d)", spanN[k], len(spanTr[k]))
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%d\t%s\n", k, pr, strings.Join(parts, " "), strings.Join(wl, ","), len(traces[k]), sp)
	}
	tw.Flush()
	fmt.Fprintf(w, "%d lifecycle keys rebuilt from %d log records and %d spans\n", len(keys), len(d.Events), len(d.Spans))
	for _, s := range ev.Dups {
		fmt.Fprintln(w, s)
	}
	for _, s := range ev.Incomplete {
		fmt.Fprintln(w, s)
	}
}

// PrintTraces prints per-trace statistics and the longest span by name.
func PrintTraces(w io.Writer, d *Data) {
	type tr struct {
		id         string
		n, bytes   int
		links      int
		start, end time.Time
		root       string
		rootStart  time.Time
	}
	m := map[string]*tr{}
	for _, s := range d.Spans {
		t := m[s.TraceID]
		if t == nil {
			t = &tr{id: s.TraceID, start: s.Start, end: s.End}
			m[s.TraceID] = t
		}
		t.n++
		t.bytes += s.Bytes
		t.links += s.Links
		if s.Start.Before(t.start) {
			t.start = s.Start
		}
		if s.End.After(t.end) {
			t.end = s.End
		}
		if strings.Trim(s.Parent, "0") == "" && (t.root == "" || s.Start.Before(t.rootStart)) {
			t.root, t.rootStart = s.Name, s.Start
		}
	}
	var ts []*tr
	for _, t := range m {
		ts = append(ts, t)
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].start.Before(ts[j].start) })
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "trace\troot span\tspans\tspan JSON bytes\tduration\tlinks")
	var totSpans, totBytes int
	var durs []float64
	for _, t := range ts {
		dur := t.end.Sub(t.start)
		durs = append(durs, dur.Seconds())
		totSpans += t.n
		totBytes += t.bytes
		id := t.id
		if len(id) > 8 {
			id = id[:8]
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%.3fs\t%d\n", id, t.root, t.n, t.bytes, dur.Seconds(), t.links)
	}
	tw.Flush()
	fmt.Fprintf(w, "%d traces, %d spans, %d bytes of span JSON (spans only, no resource), median trace duration %.3fs, max %.3fs\n",
		len(ts), totSpans, totBytes, quantile(durs, .5), quantile(durs, 1))
	max := map[string]time.Duration{}
	cnt := map[string]int{}
	for _, s := range d.Spans {
		cnt[s.Name]++
		if x := s.End.Sub(s.Start); x > max[s.Name] {
			max[s.Name] = x
		}
	}
	var names []string
	for n := range max {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return max[names[i]] > max[names[j]] })
	fmt.Fprintln(w, "longest spans by name (the open-span cost of a span held across a wait):")
	for i, n := range names {
		if i == 8 {
			break
		}
		fmt.Fprintf(w, "  %-40s max %-12s count %d\n", n, max[n].Round(time.Millisecond), cnt[n])
	}
}
