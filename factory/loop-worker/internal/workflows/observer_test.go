// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// The observer is a worker interceptor. It watches the unmodified PR workflow, in the test environment and in
// the replayer alike, and records an ordered log of inputs the workflow consumed (a PR read, an agent signal, a
// merge result), effects it issued (a child run, a merge, a posted review, a comment) and a snapshot of its
// PRView each time it asks for the next PR read. The same log feeds the model comparison for generated
// sequences (go-testing-006) and for real histories (go-testing-010). There is no production transition
// function to call: the workflow is imperative code over activities, so the observer reads its state through
// the query handler it already registers.

type obsItem struct {
	kind   string // snap, read, signal, start, effect, merge, end
	view   PRView
	st     wf.PRState
	now    time.Time
	sig    wf.AgentSignal
	id     string // child workflow ID for start
	effect string
	err    bool
	term   string // for end: the application error type, "" for a normal return
}

type recorder struct {
	mu    sync.Mutex
	items []obsItem
}

func (r *recorder) add(it obsItem) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, it)
}

func (r *recorder) log() []obsItem {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]obsItem(nil), r.items...)
}

type observer struct {
	interceptor.WorkerInterceptorBase
	rec     *recorder
	onChild func(id string, profile wf.Profile) // called in the workflow when it starts a child; used by the generator to schedule a signal
}

func (o *observer) InterceptWorkflow(ctx workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	if workflow.GetInfo(ctx).WorkflowType.Name != "PR" {
		return next
	}
	return &inbound{WorkflowInboundInterceptorBase: interceptor.WorkflowInboundInterceptorBase{Next: next}, o: o}
}

type inbound struct {
	interceptor.WorkflowInboundInterceptorBase
	o *observer
}

func (i *inbound) Init(out interceptor.WorkflowOutboundInterceptor) error {
	return i.Next.Init(&outbound{WorkflowOutboundInterceptorBase: interceptor.WorkflowOutboundInterceptorBase{Next: out}, in: i, o: i.o})
}

func (i *inbound) snapshot(ctx workflow.Context) PRView {
	v, err := i.Next.HandleQuery(ctx, &interceptor.HandleQueryInput{QueryType: wf.QueryState})
	if err != nil {
		panic(fmt.Sprintf("observer: query: %v", err))
	}
	pv := v.(PRView)
	// The query returns the live view; copy what the workflow mutates later, so the log keeps this instant.
	vm := make(map[string]string, len(pv.Verdicts))
	for k, x := range pv.Verdicts {
		vm[k] = x
	}
	pv.Verdicts = vm
	pv.Children = append([]string(nil), pv.Children...)
	return pv
}

func (i *inbound) ExecuteWorkflow(ctx workflow.Context, in *interceptor.ExecuteWorkflowInput) (any, error) {
	res, err := i.Next.ExecuteWorkflow(ctx, in)
	it := obsItem{kind: "end", view: i.snapshot(ctx)}
	var ae *temporal.ApplicationError
	if errors.As(err, &ae) {
		it.term = ae.Type()
	} else if err != nil {
		it.term = "error:" + err.Error()
	}
	i.o.rec.add(it)
	return res, err
}

func (i *inbound) HandleSignal(ctx workflow.Context, in *interceptor.HandleSignalInput) error {
	if in.SignalName == wf.SigAgent {
		var s wf.AgentSignal
		if err := converter.GetDefaultDataConverter().FromPayloads(in.Arg, &s); err == nil {
			i.o.rec.add(obsItem{kind: "signal", sig: s})
		}
	}
	return i.Next.HandleSignal(ctx, in)
}

type outbound struct {
	interceptor.WorkflowOutboundInterceptorBase
	in *inbound
	o  *observer
}

// futWrap lets the observer see an activity's result where the workflow reads it.
type futWrap struct {
	workflow.Future
	onGet func(ctx workflow.Context, ptr any, err error)
}

func (f *futWrap) Get(ctx workflow.Context, ptr any) error {
	err := f.Future.Get(ctx, ptr)
	f.onGet(ctx, ptr, err)
	return err
}

func (o *outbound) ExecuteActivity(ctx workflow.Context, name string, args ...any) workflow.Future {
	rec := o.o.rec
	switch name {
	case wf.ActReadPR:
		rec.add(obsItem{kind: "snap", view: o.in.snapshot(ctx)})
	case wf.ActMergePR:
		rec.add(obsItem{kind: "effect", effect: fmt.Sprintf("merge:%v", args[2])})
	case wf.ActPostReview:
		rec.add(obsItem{kind: "effect", effect: fmt.Sprintf("postreview:%v:%v", args[2], args[3])})
	case wf.ActComment:
		rec.add(obsItem{kind: "effect", effect: "comment"})
	}
	f := o.Next.ExecuteActivity(ctx, name, args...)
	switch name {
	case wf.ActReadPR:
		return &futWrap{f, func(ctx workflow.Context, p any, err error) {
			if st, ok := p.(*wf.PRState); ok && err == nil {
				rec.add(obsItem{kind: "read", st: *st, now: workflow.Now(ctx)})
			}
		}}
	case wf.ActMergePR:
		return &futWrap{f, func(_ workflow.Context, _ any, err error) { rec.add(obsItem{kind: "merge", err: err != nil}) }}
	}
	return f
}

func (o *outbound) ExecuteChildWorkflow(ctx workflow.Context, childType string, args ...any) workflow.ChildWorkflowFuture {
	id := workflow.GetChildWorkflowOptions(ctx).WorkflowID
	var profile wf.Profile
	if in, ok := args[0].(RunWFInput); ok {
		profile = in.Run.Profile
	}
	o.o.rec.add(obsItem{kind: "start", id: id, effect: "run:" + runLabel(id)})
	if o.o.onChild != nil {
		o.o.onChild(id, profile)
	}
	return o.Next.ExecuteChildWorkflow(ctx, childType, args...)
}

// runLabel turns a run ID "run/<repo>/<pr>/<kind>/<n>-<epoch>" into "<kind>/<n>", dropping the repo, the PR and
// the incarnation tag, which the model does not predict.
func runLabel(id string) string {
	parts := strings.Split(strings.TrimPrefix(id, "run/"), "/")
	if len(parts) < 2 {
		return id
	}
	kind, n := parts[len(parts)-2], parts[len(parts)-1]
	if i := strings.LastIndex(n, "-"); i >= 0 {
		n = n[:i]
	}
	return kind + "/" + n
}

func runKey(id string) string { return strings.TrimPrefix(id, "run/") }

// childOutcome is what a run child returned, supplied by the generator or read from a history.
type childOutcome struct {
	res wf.RunResult
	err bool
}

// compare walks the observer's log and the model together. oracle supplies each run child's outcome, because the
// workflow reads it inside a selector the observer cannot wrap. It returns the first disagreement, labelled with
// the step (the count of PR reads) where it happened, or "" when every event agrees.
func compare(m *prModel, items []obsItem, oracle func(id string) (childOutcome, bool)) string {
	var pending []string
	step := 0
	var boundID string
	settle := func() string {
		if m.awaiting == "run" && m.bound {
			o, ok := oracle(boundID)
			if !ok {
				return fmt.Sprintf("step %d: no outcome for child %s", step, boundID)
			}
			pending = append(pending, m.Apply(mInput{kind: "run", res: o.res, err: o.err})...)
		}
		return ""
	}
	diff := func(where string, view PRView) string {
		if len(pending) > 0 {
			return fmt.Sprintf("step %d (%s): model required %v, the workflow issued nothing", step, where, pending)
		}
		if got, want := projOf(view), m.project(); got != want {
			return fmt.Sprintf("step %d (%s): state differs\n  workflow %+v\n  model    %+v", step, where, got, want)
		}
		return ""
	}
	for _, it := range items {
		if it.kind != "signal" {
			if d := settle(); d != "" {
				return d
			}
		}
		switch it.kind {
		case "snap":
			if m.unmodeled {
				return ""
			}
			if step > 0 {
				if d := diff("after the previous read", it.view); d != "" {
					return d
				}
			} else if got := projOf(it.view); got != m.project() {
				return fmt.Sprintf("initial state differs: %+v", got)
			}
		case "read":
			step++
			pending = append(pending, m.Apply(mInput{kind: "read", st: it.st, now: it.now})...)
		case "signal":
			pending = append(pending, m.Apply(mInput{kind: "signal", sig: it.sig})...)
		case "merge":
			m.Apply(mInput{kind: "merge", err: it.err})
		case "start", "effect":
			if len(pending) == 0 || pending[0] != it.effect {
				return fmt.Sprintf("step %d: the workflow issued %q, the model required %v", step, it.effect, pending)
			}
			pending = pending[1:]
			if it.kind == "start" {
				m.bound, m.active, boundID = true, runKey(it.id), it.id
			}
		case "end":
			if m.unmodeled {
				return ""
			}
			if d := diff("at the end", it.view); d != "" {
				return d
			}
			if m.awaiting != "done" {
				return fmt.Sprintf("step %d: the workflow ended (%q) while the model awaits %q", step, it.term, m.awaiting)
			}
			if it.term != m.term {
				return fmt.Sprintf("step %d: the workflow ended with %q, the model with %q", step, it.term, m.term)
			}
		}
	}
	return ""
}
