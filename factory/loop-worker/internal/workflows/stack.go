// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

// The stack workflow (stack/<owner>/<repo>/<id>): it records the cut, registers each planned branch before any push,
// publishes layers bottom-up, binds each layer's PR workflow, carries a lower-layer head move upward with a fenced
// base fix, grants the merge permit only to the first unmerged layer, retargets the successor after each merge, and
// closes the issue once the last layer merged (the spike's stand-in for PlanSync).

import (
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// StackID is the stack workflow's ID.
func StackID(repo, id string) string { return "stack/" + repo + "/" + id }

// StackInput starts a stack: from a recorded split (Layers set), or for a late split (SourcePR set, Layers empty:
// the cut arrives with split_requested).
type StackInput struct {
	Repo       string
	ID         string // the short id; branches are agent/stk-<id>-l<n>
	Issue      int
	Title      string
	Source     string // the branch holding the pinned head
	SourceHead string
	SourcePR   int // late split: the PR the layers replace
	Layers     []wf.LayerPlan
	// BindDelay holds each layer's binding this long after its PR opens (a test knob for "opened before binding").
	BindDelay []time.Duration
	// MarkTerminal keeps each registration's state current (bound, merged, closed, superseded) and marks every one
	// terminal before the stack ends. Off, the registration is written once, as the design text has it.
	MarkTerminal bool
	// Idle ends a held stack after this long with no progress (the design's 30-minute no-progress timer).
	Idle  time.Duration
	T     config.Timeouts
	Hosts []string
	Class string
}

// StackView is the stack's state query.
type StackView struct {
	ID       string
	Stage    string
	Revision int
	Layers   []wf.Layer
	Permit   wf.MergePermit
	Log      []string
}

func (v *StackView) note(ctx workflow.Context, s string) {
	v.Log = append(v.Log, workflow.Now(ctx).UTC().Format("15:04:05Z")+" "+s)
}

// Stack is the stack workflow.
func Stack(ctx workflow.Context, in StackInput) error {
	id := StackID(in.Repo, in.ID)
	view := StackView{ID: id, Stage: "planning", Revision: 1}
	if err := workflow.SetQueryHandler(ctx, wf.QueryState, func() (StackView, error) { return view, nil }); err != nil {
		return err
	}
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SARepo).ValueSet(in.Repo),
		temporal.NewSearchAttributeKeyString(wf.SALoop).ValueSet("stack"),
		temporal.NewSearchAttributeKeyString(wf.SAStage).ValueSet("planning"))
	stage := func(s string) {
		view.Stage = s
		_ = workflow.UpsertTypedSearchAttributes(ctx, temporal.NewSearchAttributeKeyString(wf.SAStage).ValueSet(s))
	}
	gh := func(d time.Duration) workflow.Context { return act(ctx, "loops-github", d, 0, 5) }
	comment := func(n int, msg string) {
		if n > 0 {
			_ = workflow.ExecuteActivity(gh(time.Minute), wf.ActComment, in.Repo, n, msg).Get(ctx, nil)
		}
	}
	if in.Idle == 0 {
		in.Idle = 30 * time.Minute
	}

	// A late split waits for P's request, which carries the pinned snapshot and the cut.
	splitCh := workflow.GetSignalChannel(ctx, wf.SigSplitRequested)
	if len(in.Layers) == 0 {
		var r wf.SplitRequest
		splitCh.Receive(ctx, &r)
		in.Source, in.SourceHead, in.Layers, in.SourcePR = r.Branch, r.Head, r.Cut, r.PR
		if in.Issue == 0 {
			in.Issue = r.Issue
		}
		view.note(ctx, fmt.Sprintf("late split requested by PR #%d at %s: %d layers (%s)", r.PR, short(r.Head), len(r.Cut), r.Source))
	}
	if len(in.Layers) > 3 {
		// At most three live layers; the rest would wait as planned layers. The spike publishes three and records it.
		view.note(ctx, fmt.Sprintf("cut has %d layers; publishing the first 3, the rest would wait (not built in the spike)", len(in.Layers)))
		in.Layers = in.Layers[:3]
	}
	escalate := func(msg string) error {
		stage("escalated")
		view.note(ctx, "escalated: "+msg)
		target := in.Issue
		if target == 0 {
			target = in.SourcePR
		}
		comment(target, "Stack "+in.ID+" needs an operator: "+msg)
		return nil
	}

	// Record the cut: layer commits from the pinned head, the plan ref pushed before any layer branch.
	planRef := "agent/stk-" + in.ID + "-plan"
	var plan struct {
		Base      string
		Commits   []string
		Uncovered []string
		PlanRef   string
	}
	if err := workflow.ExecuteActivity(gh(10*time.Minute), wf.ActPlanLayers, map[string]any{
		"Repo": in.Repo, "Stack": id, "Source": in.Source, "SourceHead": in.SourceHead, "PlanRef": planRef, "Layers": in.Layers,
	}).Get(ctx, &plan); err != nil {
		return escalate("the cut could not be recorded: " + err.Error())
	}
	n := len(in.Layers)
	view.Layers = make([]wf.Layer, n)
	for i, lp := range in.Layers {
		if lp.ID == "" {
			lp.ID = fmt.Sprintf("L%d", i+1)
		}
		l := wf.Layer{LayerPlan: lp, Branch: fmt.Sprintf("agent/stk-%s-l%d", in.ID, i+1), Commit: plan.Commits[i], Head: plan.Commits[i], Base: "main"}
		if i > 0 {
			l.Base = view.Layers[i-1].Branch
		}
		view.Layers[i] = l
	}
	view.note(ctx, fmt.Sprintf("cut recorded at revision 1: base %s, %d layers, plan ref %s, uncovered files to the top layer: %v", short(plan.Base), n, planRef, plan.Uncovered))
	goal := func() string {
		var b strings.Builder
		b.WriteString(fmt.Sprintf("Stack %s for issue #%d (%s). Order, bottom first:", in.ID, in.Issue, in.Title))
		for i, l := range view.Layers {
			b.WriteString(fmt.Sprintf(" %d) %s on %s;", i+1, l.Purpose, l.Branch))
		}
		return b.String()
	}
	register := func(i int, state string) {
		l := view.Layers[i]
		_ = workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 5), wf.ActRegisterBranch,
			wf.Registration{Branch: l.Branch, Stack: id, Layer: l.ID, PR: l.PR, State: state, Revision: view.Revision}).Get(ctx, nil)
	}
	prIn := func(pr int) PRInput { return PRInput{Repo: in.Repo, PR: pr, T: in.T, Hosts: in.Hosts, Class: in.Class} }
	msgN := 0
	send := func(i int, kind string) {
		l := view.Layers[i]
		msgN++
		s := wf.StackState{MsgID: fmt.Sprintf("%s/r%d/%d", in.ID, view.Revision, msgN), Stack: id, Layer: l.ID, Index: i + 1, Count: n,
			Revision: view.Revision, Kind: kind, Base: l.Base, Goal: goal()}
		if i > 0 {
			s.Pred = view.Layers[i-1].Branch
		}
		// Signal-with-start: binding works whether it arrives before or after the gateway's opened event.
		if err := workflow.ExecuteActivity(gh(time.Minute), wf.ActBindLayer, prIn(l.PR), s).Get(ctx, nil); err != nil {
			view.note(ctx, fmt.Sprintf("%s to layer %d failed: %v", kind, i+1, err))
		}
	}

	sendFix := func(i int, from, to string) {
		l := view.Layers[i]
		msgN++
		s := wf.StackState{MsgID: fmt.Sprintf("%s/r%d/%d", in.ID, view.Revision, msgN), Stack: id, Layer: l.ID, Index: i + 1, Count: n,
			Revision: view.Revision, Kind: "base_fixed", Base: l.Base, Goal: goal(), Pred: view.Layers[i-1].Branch, FromHead: from, ToHead: to}
		_ = workflow.ExecuteActivity(gh(time.Minute), wf.ActBindLayer, prIn(l.PR), s).Get(ctx, nil)
	}

	// Publish bottom-up: register, push, confirm the remote tip, open the PR, bind.
	stage("publishing")
	for i := range view.Layers {
		register(i, "planned")
		var how string
		if err := workflow.ExecuteActivity(gh(5*time.Minute), wf.ActPushLayer, in.Repo, planRef, view.Layers[i].Branch, view.Layers[i].Commit).Get(ctx, &how); err != nil {
			return escalate(fmt.Sprintf("layer %d did not publish: %v", i+1, err))
		}
		title := fmt.Sprintf("%s (layer %d of %d)", in.Title, i+1, n)
		body := fmt.Sprintf("Layer %d of %d of stack `%s`, part of #%d.\n\n%s\n\nBase: `%s`. Review only this layer's diff against its base; the stack goal and order are in the review brief.",
			i+1, n, in.ID, in.Issue, view.Layers[i].Purpose, view.Layers[i].Base)
		var pr int
		if err := workflow.ExecuteActivity(gh(2*time.Minute), wf.ActOpenLayerPR, in.Repo, view.Layers[i].Branch, view.Layers[i].Base, title, body).Get(ctx, &pr); err != nil {
			return escalate(fmt.Sprintf("layer %d's PR did not open: %v", i+1, err))
		}
		view.Layers[i].PR = pr
		view.note(ctx, fmt.Sprintf("layer %d %s (%s) PR #%d base %s", i+1, how, short(view.Layers[i].Commit), pr, view.Layers[i].Base))
	}
	// Bind every layer by signal-with-start. Layers with no hold first, then the held ones (a knob) in order.
	bindAt := func(i int) {
		send(i, "bind")
		view.Layers[i].Bound = true
		register(i, "bound")
		view.note(ctx, fmt.Sprintf("layer %d bound (PR #%d)", i+1, view.Layers[i].PR))
	}
	delay := func(i int) time.Duration {
		if i < len(in.BindDelay) {
			return in.BindDelay[i]
		}
		return 0
	}
	for i := range view.Layers {
		if delay(i) == 0 {
			bindAt(i)
		}
	}
	waited := time.Duration(0)
	for i := range view.Layers {
		if d := delay(i); d > 0 {
			if d > waited {
				view.note(ctx, fmt.Sprintf("binding of layer %d held until %s after publication (knob)", i+1, d))
				_ = workflow.Sleep(ctx, d-waited)
				waited = d
			}
			bindAt(i)
		}
	}
	if in.SourcePR > 0 {
		// Supersede the source PR only after every replacement is bound.
		msgN++
		s := wf.StackState{MsgID: fmt.Sprintf("%s/r%d/%d", in.ID, view.Revision, msgN), Stack: id, Kind: "supersede", Revision: view.Revision,
			Goal: fmt.Sprintf("Replaced by stack %s: %s", in.ID, prList(view.Layers))}
		_ = workflow.ExecuteActivity(gh(time.Minute), wf.ActBindLayer, prIn(in.SourcePR), s).Get(ctx, nil)
		if in.MarkTerminal {
			_ = workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 5), wf.ActRegisterBranch,
				wf.Registration{Branch: in.Source, Stack: id, Layer: "source", PR: in.SourcePR, State: "superseded"}).Get(ctx, nil)
		}
		view.note(ctx, fmt.Sprintf("source PR #%d superseded", in.SourcePR))
	}

	stage("coordinating")
	ls := workflow.GetSignalChannel(ctx, wf.SigLayerState)
	var seen []string
	permitFor, seq := -1, 0
	last := workflow.Now(ctx)
	escalated := false
	idx := func(layer string) int {
		for i, l := range view.Layers {
			if l.ID == layer {
				return i
			}
		}
		return -1
	}
	// carry moves a lower layer's new tip up through each unmerged descendant, in order.
	carry := func(from int) {
		for j := from + 1; j < n; j++ {
			if view.Layers[j].Merged || view.Layers[j].Closed {
				continue
			}
			var r struct {
				Before, After string
				Clean, Moved  bool
			}
			if err := workflow.ExecuteActivity(gh(10*time.Minute), wf.ActBaseFixLayer, in.Repo, view.Layers[j].Branch, view.Layers[j-1].Branch).Get(ctx, &r); err != nil {
				view.note(ctx, fmt.Sprintf("base fix of layer %d failed: %v", j+1, err))
				_ = escalate(fmt.Sprintf("layer %d could not take layer %d's new tip: %v", j+1, j, err))
				return
			}
			if !r.Moved {
				continue
			}
			view.Layers[j].Head = r.After
			view.note(ctx, fmt.Sprintf("base fix: layer %d %s -> %s (merged layer %d's tip, clean=%t)", j+1, short(r.Before), short(r.After), j, r.Clean))
			sendFix(j, r.Before, r.After)
		}
	}
	merged := func(i int, sha string) {
		if view.Layers[i].Merged {
			return
		}
		var ok bool
		_ = workflow.ExecuteActivity(gh(time.Minute), wf.ActContainsCommit, in.Repo, view.Layers[i].Head, sha).Get(ctx, &ok)
		view.Layers[i].Merged, view.Layers[i].MergeSHA = true, sha
		view.note(ctx, fmt.Sprintf("layer %d merged as %s; contains its tip %s: %t", i+1, short(sha), short(view.Layers[i].Head), ok))
		if in.MarkTerminal {
			register(i, "merged")
		}
		if permitFor == i {
			permitFor = -1
		}
		if s := i + 1; s < n && !view.Layers[s].Merged {
			var rr struct {
				Before, After, State string
				Changed              bool
			}
			if err := workflow.ExecuteActivity(gh(2*time.Minute), wf.ActRetargetPR, in.Repo, view.Layers[s].PR, "main").Get(ctx, &rr); err != nil {
				view.note(ctx, fmt.Sprintf("retarget of layer %d failed: %v", s+1, err))
				return
			}
			view.Layers[s].Base = rr.After
			who := "the stack retargeted it"
			if !rr.Changed {
				who = "it was already retargeted (not by the stack)"
			}
			view.note(ctx, fmt.Sprintf("layer %d PR #%d base %s -> %s, %s; state %s", s+1, view.Layers[s].PR, rr.Before, rr.After, who, rr.State))
			send(s, "retargeted")
		}
	}
	for {
		first := -1
		held := false
		for i, l := range view.Layers {
			if l.Closed && !l.Merged {
				held = true
			}
			if !l.Merged && first < 0 {
				first = i
			}
		}
		if first < 0 {
			break
		}
		if held {
			if !escalated {
				escalated = true
				_ = escalate("a layer closed before merging; the layers above it are held")
				stage("held")
			}
			if workflow.Now(ctx).Sub(last) > in.Idle {
				view.note(ctx, "no progress within the no-progress timer; the stack ends held")
				return finishStack(ctx, in, &view, "ended_held")
			}
		} else if permitFor != first && view.Layers[first].Bound && view.Layers[first].Base == "main" {
			seq++
			permitFor = first
			view.Permit = wf.MergePermit{Stack: id, Layer: view.Layers[first].ID, Revision: view.Revision, Seq: seq, Grant: true, Base: "main"}
			_ = workflow.ExecuteActivity(gh(time.Minute), wf.ActSignalStack, PRID(in.Repo, view.Layers[first].PR), wf.SigMergePermit, view.Permit).Get(ctx, nil)
			view.note(ctx, fmt.Sprintf("merge permit %d to layer %d (PR #%d)", seq, first+1, view.Layers[first].PR))
		}
		reconcile := false
		sel := workflow.NewSelector(ctx)
		tctx, cancel := workflow.WithCancel(ctx)
		sel.AddFuture(workflow.NewTimer(tctx, time.Minute), func(workflow.Future) { reconcile = true })
		sel.AddReceive(ls, func(c workflow.ReceiveChannel, _ bool) {
			var s wf.LayerState
			c.Receive(ctx, &s)
			var dup bool
			if seen, dup = remember(seen, s.MsgID); dup {
				return
			}
			i := idx(s.Layer)
			if i < 0 {
				return
			}
			last = workflow.Now(ctx)
			switch s.Kind {
			case "merged":
				merged(i, s.MergeSHA)
			case "closed":
				if !view.Layers[i].Closed {
					view.Layers[i].Closed = true
					view.note(ctx, fmt.Sprintf("layer %d PR #%d closed unmerged (reported by its PR workflow)", i+1, s.PR))
					// The registration stays live while the stack runs, so a reopen waits for the stack to bind it again.
				}
			case "progress":
				if s.Head != "" && s.Head != view.Layers[i].Head {
					view.note(ctx, fmt.Sprintf("layer %d head %s -> %s (%s)", i+1, short(view.Layers[i].Head), short(s.Head), s.Stage))
					view.Layers[i].Head = s.Head
					carry(i)
				}
			}
		})
		sel.Select(ctx)
		cancel()
		if !reconcile {
			continue
		}
		// Reconcile against GitHub: heads, merges, closes and reopens the signals may have missed.
		for i := range view.Layers {
			l := view.Layers[i]
			if l.Merged || l.PR == 0 {
				continue
			}
			var st wf.PRState
			if err := workflow.ExecuteActivity(gh(2*time.Minute), wf.ActReadPR, in.Repo, l.PR).Get(ctx, &st); err != nil {
				continue
			}
			switch {
			case st.Merged:
				last = workflow.Now(ctx)
				merged(i, st.MergeSHA)
			case !st.Open && !l.Closed:
				view.Layers[i].Closed = true
				view.note(ctx, fmt.Sprintf("layer %d PR #%d closed unmerged (seen by reconcile)", i+1, l.PR))
				// The registration stays live while the stack runs (see above).
			case st.Open && l.Closed:
				last = workflow.Now(ctx)
				view.Layers[i].Closed = false
				escalated = false
				view.note(ctx, fmt.Sprintf("layer %d PR #%d reopened; binding again", i+1, l.PR))
				send(i, "bind")
				stage("coordinating")
			case st.Open && st.HeadSHA != l.Head:
				last = workflow.Now(ctx)
				view.note(ctx, fmt.Sprintf("layer %d head %s -> %s (seen by reconcile)", i+1, short(l.Head), short(st.HeadSHA)))
				view.Layers[i].Head = st.HeadSHA
				carry(i)
			}
		}
	}
	// Every layer merged: the stack completes the issue once (PlanSync's stand-in) and ends.
	if in.Issue > 0 {
		_ = workflow.ExecuteActivity(gh(2*time.Minute), wf.ActCloseIssue, in.Repo, in.Issue).Get(ctx, nil)
		view.note(ctx, fmt.Sprintf("all %d layers merged; issue #%d closed", n, in.Issue))
	}
	return finishStack(ctx, in, &view, "done")
}

// finishStack marks every registration it owns terminal (with MarkTerminal) and ends.
func finishStack(ctx workflow.Context, in StackInput, view *StackView, end string) error {
	if in.MarkTerminal {
		for i, l := range view.Layers {
			state := "closed"
			if l.Merged {
				state = "merged"
			}
			_ = workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 5), wf.ActRegisterBranch,
				wf.Registration{Branch: l.Branch, Stack: view.ID, Layer: l.ID, PR: l.PR, State: state}).Get(ctx, nil)
			view.Layers[i].Closed = view.Layers[i].Closed || !l.Merged
		}
		view.note(ctx, "every registration marked terminal")
	} else {
		view.note(ctx, "registrations left as written (no terminal mark)")
	}
	view.Stage = end
	_ = workflow.UpsertTypedSearchAttributes(ctx, temporal.NewSearchAttributeKeyString(wf.SAStage).ValueSet(end))
	return nil
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func prList(ls []wf.Layer) string {
	var p []string
	for _, l := range ls {
		p = append(p, fmt.Sprintf("#%d", l.PR))
	}
	return strings.Join(p, ", ")
}

// ParseSizing reads a sizing review's answer: the last SIZE block.
func ParseSizing(answer string) (split bool, layers []wf.LayerPlan, reason string, ok bool) {
	lines := strings.Split(answer, "\n")
	at := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(strings.Trim(l, "`*")), "SIZE:") {
			at = i
		}
	}
	if at < 0 {
		return false, nil, "", false
	}
	head := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.Trim(lines[at], "`*")), "SIZE:"))
	if strings.HasPrefix(head, "OVERRIDE") {
		return false, nil, strings.TrimSpace(strings.TrimPrefix(head, "OVERRIDE")), true
	}
	if !strings.HasPrefix(head, "SPLIT") {
		return false, nil, "", false
	}
	layers = ParseCut(strings.Join(lines[at+1:], "\n"), "LAYER:")
	return true, layers, "", len(layers) >= 2
}

// ParseCut reads "<prefix> purpose | path, path" lines.
func ParseCut(text, prefix string) []wf.LayerPlan {
	var out []wf.LayerPlan
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "`*-"))
		if !strings.HasPrefix(l, prefix) {
			continue
		}
		parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(l, prefix)), "|", 2)
		if len(parts) != 2 {
			continue
		}
		var paths []string
		for _, p := range strings.Split(parts[1], ",") {
			if p = strings.Trim(strings.TrimSpace(p), "`"); p != "" {
				paths = append(paths, p)
			}
		}
		if len(paths) > 0 {
			out = append(out, wf.LayerPlan{ID: fmt.Sprintf("L%d", len(out)+1), Purpose: strings.TrimSpace(parts[0]), Paths: paths})
		}
	}
	return out
}
