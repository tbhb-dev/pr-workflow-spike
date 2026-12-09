// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"fmt"
	"html"
	"html/template"
	"strings"
)

// node is one box of P's state machine. Stages the PR workflow upserts map onto these nodes.
type node struct {
	id, label string
	x, y      int
}

const nodeW, nodeH = 120, 48

var nodes = []node{
	{"build", "build", 20, 110},
	{"ci", "CI", 190, 110},
	{"review", "review", 360, 110},
	{"queue", "queue", 530, 110},
	{"merged", "merged", 700, 110},
	{"base", "base-merge", 275, 15},
	{"fix", "fix", 275, 215},
	{"failed", "failed", 700, 215},
}

type edge struct {
	from, to       string
	x1, y1, x2, y2 int
	dashed         bool
}

// edges follow the order in P: build opens the PR; CI then review then the queue; CI failures and
// requested changes go to fix; a moved base goes to base-merge; limits and timeouts fail the PR.
var edges = []edge{
	{"build", "ci", 140, 134, 190, 134, false}, {"ci", "review", 310, 134, 360, 134, false},
	{"review", "queue", 480, 134, 530, 134, false}, {"queue", "merged", 650, 134, 700, 134, false},
	{"ci", "fix", 265, 158, 300, 215, false}, {"fix", "ci", 275, 239, 235, 158, false}, {"review", "fix", 410, 158, 370, 215, false},
	{"ci", "base", 265, 110, 300, 63, false}, {"base", "ci", 275, 39, 235, 110, false},
	{"fix", "failed", 395, 239, 700, 239, true}, {"review", "failed", 450, 158, 700, 225, true}, {"queue", "failed", 640, 158, 740, 215, true},
}

// nodeOf maps a TbhbStage value onto a diagram node.
func nodeOf(stage string) string {
	switch stage {
	case "ci", "start":
		return "ci"
	case "fix", "changes_requested":
		return "fix"
	case "review":
		return "review"
	case "base_merge":
		return "base"
	case "merge", "in_queue":
		return "queue"
	case "merged":
		return "merged"
	case "closed", "needs_human":
		return "failed"
	}
	return ""
}

// stageCounts counts the visits of each node in the stage history.
func stageCounts(steps []Step) map[string]int {
	c := map[string]int{}
	prev := ""
	for _, s := range steps {
		if n := nodeOf(s.Stage); n != "" && n != prev {
			c[n]++
			prev = n
		}
	}
	return c
}

// diagramSVG draws the state machine for d. buildIssue is the issue number of the build that opened the PR ("" if none found).
func diagramSVG(d *PRDetail, buildIssue string) template.HTML {
	counts := stageCounts(d.Steps)
	cur := nodeOf(d.Stage)
	failed := d.Status == "Failed" || d.Status == "Terminated" || d.Status == "TimedOut" || d.Status == "Canceled"
	if failed {
		counts["failed"]++
	}
	if buildIssue != "" {
		counts["build"] = 1
	}
	var b strings.Builder
	b.WriteString(`<svg class="sm" viewBox="0 0 840 285" width="840" height="285" role="img" aria-label="PR workflow state machine">`)
	b.WriteString(`<defs><marker id="ah" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path class="ah" d="M0 0L10 5L0 10z"/></marker></defs>`)
	for _, e := range edges {
		cls := "edge"
		if e.dashed {
			cls += " dash"
		}
		if counts[e.from] > 0 && counts[e.to] > 0 {
			cls += " used"
		}
		fmt.Fprintf(&b, `<line class="%s" x1="%d" y1="%d" x2="%d" y2="%d" marker-end="url(#ah)"/>`, cls, e.x1, e.y1, e.x2, e.y2)
	}
	for _, n := range nodes {
		cls := "node"
		if counts[n.id] > 0 {
			cls += " visited"
		}
		if n.id == cur {
			cls += " current"
			if d.Status == "Completed" && n.id == "merged" {
				cls += " ok"
			}
		}
		if n.id == "failed" && failed {
			cls += " bad current"
		}
		if failed && n.id == cur && n.id != "failed" {
			cls += " bad"
		}
		sub := ""
		switch {
		case n.id == "build" && buildIssue != "":
			sub = "issue #" + buildIssue
		case n.id == "failed" && failed:
			sub = strings.ToLower(d.Status)
		case n.id == cur && d.Status == "Running":
			sub = "now"
		case counts[n.id] > 0:
			sub = fmt.Sprintf("×%d", counts[n.id])
		}
		fmt.Fprintf(&b, `<g class="%s"><rect x="%d" y="%d" width="%d" height="%d" rx="8"/><text x="%d" y="%d" class="l">%s</text>`,
			cls, n.x, n.y, nodeW, nodeH, n.x+nodeW/2, n.y+21, html.EscapeString(n.label))
		if sub != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" class="s">%s</text>`, n.x+nodeW/2, n.y+39, html.EscapeString(sub))
		}
		b.WriteString(`</g>`)
	}
	b.WriteString(`<text x="420" y="278" class="s">dashed: a limit or timeout fails the PR workflow; blue: visited; thick: current step</text></svg>`)
	return template.HTML(b.String()) //nolint:gosec // every dynamic value is escaped or numeric
}
