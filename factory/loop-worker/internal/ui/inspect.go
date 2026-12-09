// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// Inspector reads one workflow execution: DescribeWorkflowExecution and the event history. Nothing
// the diagram shows comes from anywhere else.
type Inspector interface {
	Describe(ctx context.Context, id, runID string) (*workflowservice.DescribeWorkflowExecutionResponse, error)
	History(ctx context.Context, id, runID string) ([]*historypb.HistoryEvent, error)
}

// Describe implements Inspector on the visibility adapter, so the UI needs no new wiring.
func (t *temporalVisibility) Describe(ctx context.Context, id, runID string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	return t.c.DescribeWorkflowExecution(ctx, id, runID)
}

// History implements Inspector.
func (t *temporalVisibility) History(ctx context.Context, id, runID string) ([]*historypb.HistoryEvent, error) {
	it := t.c.GetWorkflowHistory(ctx, id, runID, false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	var out []*historypb.HistoryEvent
	for it.HasNext() {
		ev, err := it.Next()
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// Step is one entry of the stage history of a PR workflow (a TbhbStage upsert).
type Step struct {
	Stage string
	At    time.Time
}

// ActivityView is one activity of a workflow, closed or pending.
type ActivityView struct {
	Name, Queue, Host, State, Detail string
	Attempt                          int32
	At                               time.Time
}

// ChildView is a run (or build) child workflow of a PR workflow and its activities.
type ChildView struct {
	ID, RunID, Profile, Status, Host, ClaimedBy, Detail string
	Run                                                 string // the agent run's id (its launch name), as in its identity
	Started, Closed                                     time.Time
	HostLosses                                          int
	Attempts                                            int32 // the highest attempt of any of its activities
	Activities                                          []ActivityView
}

// TimelineItem is one line of the event timeline.
type TimelineItem struct {
	At       time.Time
	Workflow string
	Text     string
}

// PRDetail is everything the page shows about one PR workflow execution.
type PRDetail struct {
	ID, RunID, Type, Status, Stage, Failure, ContinuedFrom string
	Started, Closed                                        time.Time
	Steps                                                  []Step         // consecutive duplicates collapsed
	Activities                                             []ActivityView // one per activity name
	Children                                               []ChildView
	Timeline                                               []TimelineItem
}

const maxTimeline = 250 // newest lines kept

var dc = converter.GetDefaultDataConverter()

// decodeMap decodes a result payload to a generic map; nil when it is not an object.
func decodeMap(p *commonpb.Payloads) map[string]any {
	if p == nil {
		return nil
	}
	var m map[string]any
	if err := dc.FromPayloads(p, &m); err != nil {
		return nil
	}
	return m
}

func str(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// hostOf is the host a task queue names: runs-<host> and claim-<host> do; the class queue is a
// runs- queue too, so the caller decides whether the queue is a host's.
func hostOf(queue string) string {
	for _, p := range []string{"runs-", "claim-"} {
		if strings.HasPrefix(queue, p) {
			return strings.TrimPrefix(queue, p)
		}
	}
	return ""
}

// parsed is the result of walking one workflow's history.
type parsed struct {
	Status, Failure, ContinuedFrom string
	Type                           string
	Steps                          []Step
	Acts                           []ActivityView
	Kids                           []kid
	Timeline                       []TimelineItem
	Result                         map[string]any
}

type kid struct {
	ID, RunID, Type, Status string
	Started, Closed         time.Time
	Result                  map[string]any
	Err                     string
}

// quiet activities of the PR parent that fire every pass; they reach the timeline only when they struggle.
var quiet = map[string]bool{"ReadPR": true, "RecordApplied": true, "ReleaseCap": true}

func walk(wfID string, evs []*historypb.HistoryEvent) parsed {
	p := parsed{}
	acts := map[int64]*ActivityView{}
	var order []int64
	kids := map[int64]*kid{}
	var korder []int64
	sigRun := 0 // consecutive identical signals collapse into one timeline line
	add := func(at time.Time, text string) {
		if !strings.HasPrefix(text, "signal ") {
			sigRun = 0
		}
		p.Timeline = append(p.Timeline, TimelineItem{At: at, Workflow: wfID, Text: text})
	}
	for _, e := range evs {
		at := e.GetEventTime().AsTime()
		id := e.GetEventId()
		switch e.GetEventType() {
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED:
			a := e.GetWorkflowExecutionStartedEventAttributes()
			p.Type = a.GetWorkflowType().GetName()
			p.ContinuedFrom = a.GetContinuedExecutionRunId()
			add(at, "workflow started"+map[bool]string{true: " (continued as new)", false: ""}[p.ContinuedFrom != ""])
		case enumspb.EVENT_TYPE_UPSERT_WORKFLOW_SEARCH_ATTRIBUTES:
			f := e.GetUpsertWorkflowSearchAttributesEventAttributes().GetSearchAttributes().GetIndexedFields()
			if s := attr(dc, f["TbhbStage"]); s != "" {
				if n := len(p.Steps); n == 0 || p.Steps[n-1].Stage != s {
					p.Steps = append(p.Steps, Step{s, at})
					add(at, "stage → "+s)
				}
			}
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_SIGNALED:
			sa := e.GetWorkflowExecutionSignaledEventAttributes()
			txt := "signal " + sa.GetSignalName()
			if m := decodeMap(sa.GetInput()); sa.GetSignalName() == wf.SigAgent && m != nil {
				// An agent report: say which run made it (the service sets these from the run's identity).
				txt += " " + str(m, "kind") + " from run " + str(m, "run_id") + " (" + str(m, "step") + ")"
			}
			if n := len(p.Timeline); n > 0 && sigRun > 0 && strings.HasPrefix(p.Timeline[n-1].Text, txt) {
				sigRun++
				p.Timeline[n-1].Text = txt + " ×" + strconv.Itoa(sigRun)
				break
			}
			sigRun = 1
			add(at, txt)
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED:
			a := e.GetActivityTaskScheduledEventAttributes()
			q := a.GetTaskQueue().GetName()
			av := &ActivityView{Name: a.GetActivityType().GetName(), Queue: q, State: "scheduled", Attempt: 1, At: at}
			if !strings.HasPrefix(q, "runs-") || av.Name == "RunHarness" || av.Name == "RunStep" || av.Name == "ReleaseHost" {
				av.Host = hostOf(q)
			}
			acts[id] = av
			order = append(order, id)
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_STARTED:
			a := e.GetActivityTaskStartedEventAttributes()
			if av := acts[a.GetScheduledEventId()]; av != nil {
				av.State, av.Attempt = "started", a.GetAttempt()
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_COMPLETED:
			a := e.GetActivityTaskCompletedEventAttributes()
			if av := acts[a.GetScheduledEventId()]; av != nil {
				av.State, av.At = "completed", at
				if m := decodeMap(a.GetResult()); m != nil && av.Name == "ClaimHost" {
					av.Host = str(m, "Host")
				}
				if m := decodeMap(a.GetResult()); m != nil && av.Name == "RunHarness" {
					av.Detail = "exit " + str(m, "ExitCode")
				}
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_FAILED:
			a := e.GetActivityTaskFailedEventAttributes()
			if av := acts[a.GetScheduledEventId()]; av != nil {
				av.State, av.At, av.Detail = "failed", at, a.GetFailure().GetMessage()
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_TIMED_OUT:
			a := e.GetActivityTaskTimedOutEventAttributes()
			if av := acts[a.GetScheduledEventId()]; av != nil {
				av.State, av.At, av.Detail = "timed_out", at, a.GetFailure().GetMessage()
			}
		case enumspb.EVENT_TYPE_START_CHILD_WORKFLOW_EXECUTION_INITIATED:
			a := e.GetStartChildWorkflowExecutionInitiatedEventAttributes()
			kids[id] = &kid{ID: a.GetWorkflowId(), Type: a.GetWorkflowType().GetName(), Status: "Initiated", Started: at}
			korder = append(korder, id)
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_STARTED:
			a := e.GetChildWorkflowExecutionStartedEventAttributes()
			if k := kids[a.GetInitiatedEventId()]; k != nil {
				k.RunID, k.Status, k.Started = a.GetWorkflowExecution().GetRunId(), "Running", at
				add(at, "child started: "+k.ID)
			}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_COMPLETED:
			a := e.GetChildWorkflowExecutionCompletedEventAttributes()
			if k := kids[a.GetInitiatedEventId()]; k != nil {
				k.Status, k.Closed, k.Result = "Completed", at, decodeMap(a.GetResult())
				add(at, "child completed: "+k.ID)
			}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_FAILED:
			a := e.GetChildWorkflowExecutionFailedEventAttributes()
			if k := kids[a.GetInitiatedEventId()]; k != nil {
				k.Status, k.Closed, k.Err = "Failed", at, a.GetFailure().GetMessage()
				add(at, "child failed: "+k.ID+" ("+k.Err+")")
			}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_TERMINATED:
			if k := kids[e.GetChildWorkflowExecutionTerminatedEventAttributes().GetInitiatedEventId()]; k != nil {
				k.Status, k.Closed = "Terminated", at
				add(at, "child terminated: "+k.ID)
			}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_CANCELED:
			if k := kids[e.GetChildWorkflowExecutionCanceledEventAttributes().GetInitiatedEventId()]; k != nil {
				k.Status, k.Closed = "Canceled", at
			}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_TIMED_OUT:
			if k := kids[e.GetChildWorkflowExecutionTimedOutEventAttributes().GetInitiatedEventId()]; k != nil {
				k.Status, k.Closed = "TimedOut", at
			}
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_COMPLETED:
			p.Status = "Completed"
			p.Result = decodeMap(e.GetWorkflowExecutionCompletedEventAttributes().GetResult())
			add(at, "workflow completed")
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_FAILED:
			p.Status, p.Failure = "Failed", e.GetWorkflowExecutionFailedEventAttributes().GetFailure().GetMessage()
			add(at, "workflow failed: "+p.Failure)
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_TERMINATED:
			p.Status = "Terminated"
			add(at, "workflow terminated: "+e.GetWorkflowExecutionTerminatedEventAttributes().GetReason())
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_CONTINUED_AS_NEW:
			p.Status = "ContinuedAsNew"
			add(at, "continued as new")
		}
	}
	for _, id := range order {
		av := acts[id]
		p.Acts = append(p.Acts, *av)
		struggling := av.Attempt > 1 || av.State == "failed" || av.State == "timed_out"
		if !quiet[av.Name] || struggling {
			txt := av.Name + " " + av.State
			if av.Host != "" {
				txt += " on " + av.Host
			}
			if av.Attempt > 1 {
				txt += " (attempt " + strconv.Itoa(int(av.Attempt)) + ")"
			}
			if av.State != "scheduled" && av.State != "started" {
				p.Timeline = append(p.Timeline, TimelineItem{At: av.At, Workflow: wfID, Text: txt})
			}
		}
	}
	for _, id := range korder {
		p.Kids = append(p.Kids, *kids[id])
	}
	return p
}

// mergePending folds Describe's pending activities (in-flight, with live attempt counts) into the list.
func mergePending(acts []ActivityView, d *workflowservice.DescribeWorkflowExecutionResponse) []ActivityView {
	for _, pa := range d.GetPendingActivities() {
		name := pa.GetActivityType().GetName()
		for i := len(acts) - 1; i >= 0; i-- {
			if acts[i].Name == name && (acts[i].State == "scheduled" || acts[i].State == "started") {
				acts[i].Attempt = pa.GetAttempt()
				acts[i].State = strings.ToLower(strings.TrimPrefix(pa.GetState().String(), "PENDING_ACTIVITY_STATE_"))
				if f := pa.GetLastFailure().GetMessage(); f != "" {
					acts[i].Detail = f
				}
				break
			}
		}
	}
	return acts
}

// Viz builds PRDetail values from an Inspector and caches the histories of closed runs.
type Viz struct {
	In    Inspector
	mu    sync.Mutex
	cache map[string]*parsed // run id → parse of a closed run
}

// PR reads the PR workflow's latest run, then each of its children's current histories.
func (v *Viz) PR(ctx context.Context, id string) (*PRDetail, error) {
	d, err := v.In.Describe(ctx, id, "")
	if err != nil {
		return nil, err
	}
	info := d.GetWorkflowExecutionInfo()
	runID := info.GetExecution().GetRunId()
	evs, err := v.In.History(ctx, id, runID)
	if err != nil {
		return nil, err
	}
	p := walk(id, evs)
	out := &PRDetail{
		ID: id, RunID: runID, Type: p.Type, Status: statusName(info.GetStatus()), Failure: p.Failure,
		ContinuedFrom: p.ContinuedFrom, Started: info.GetStartTime().AsTime(), Steps: p.Steps,
		Activities: summarize(mergePending(p.Acts, d)), Timeline: p.Timeline,
	}
	if info.GetCloseTime() != nil {
		out.Closed = info.GetCloseTime().AsTime()
	}
	if n := len(p.Steps); n > 0 {
		out.Stage = p.Steps[n-1].Stage
	}
	for _, k := range p.Kids {
		cv := ChildView{ID: k.ID, RunID: k.RunID, Status: k.Status, Started: k.Started, Closed: k.Closed, Detail: k.Err}
		if key, ok := strings.CutPrefix(k.ID, "run/"); ok {
			cv.Run = workflows.LaunchName(key)
		}
		if k.Result != nil {
			cv.Host, cv.ClaimedBy = str(k.Result, "Host"), str(k.Result, "ClaimedBy")
			if n, ok := k.Result["HostLosses"].(float64); ok {
				cv.HostLosses = int(n)
			}
			if cv.Detail == "" {
				cv.Detail = trimDetail(str(k.Result, "Detail"))
			}
		}
		if k.RunID != "" {
			cp, cd := v.child(ctx, k)
			if cp != nil {
				cv.Profile = stageOf(cp)
				cv.Activities = cp.Acts
				if cd != nil {
					cv.Activities = mergePending(cv.Activities, cd)
				}
				for _, a := range cv.Activities {
					cv.Attempts = max(cv.Attempts, a.Attempt)
					if cv.Host == "" && a.Host != "" {
						cv.Host = a.Host
					}
				}
				out.Timeline = append(out.Timeline, cp.Timeline...)
			}
		}
		out.Children = append(out.Children, cv)
	}
	defer func() {
		if n := len(out.Timeline); n > maxTimeline {
			out.Timeline = out.Timeline[n-maxTimeline:]
		}
	}()
	sort.SliceStable(out.Timeline, func(i, j int) bool { return out.Timeline[i].At.Before(out.Timeline[j].At) })
	return out, nil
}

var exitRe = regexp.MustCompile(`exit_code=(\S+)`)

// trimDetail keeps a run's exit code and drops the launcher's raw line, which names real hosts and accounts.
func trimDetail(d string) string {
	if m := exitRe.FindStringSubmatch(d); m != nil {
		return "exit code " + m[1]
	}
	if len(d) > 100 {
		d = d[:100] + "…"
	}
	return d
}

// summarize folds the parent's activities into one row per name: the parent polls ReadPR every pass,
// and a row per call buries the rest. Attempt is the highest seen; Detail the last failure.
func summarize(acts []ActivityView) []ActivityView {
	var out []ActivityView
	idx := map[string]int{}
	counts := map[string]int{}
	for _, a := range acts {
		i, ok := idx[a.Name]
		if !ok {
			idx[a.Name] = len(out)
			out = append(out, a)
			counts[a.Name] = 1
			continue
		}
		counts[a.Name]++
		prev := out[i]
		a.Attempt = max(a.Attempt, prev.Attempt)
		if a.Detail == "" {
			a.Detail = prev.Detail
		}
		out[i] = a
	}
	for i := range out {
		out[i].Name += " ×" + strconv.Itoa(counts[strings.Fields(out[i].Name)[0]])
	}
	return out
}

func stageOf(p *parsed) string {
	if len(p.Steps) > 0 {
		return p.Steps[0].Stage
	}
	return ""
}

// child returns the parse of a child run's history; closed runs come from the cache.
func (v *Viz) child(ctx context.Context, k kid) (*parsed, *workflowservice.DescribeWorkflowExecutionResponse) {
	closed := k.Status != "Running" && k.Status != "Initiated"
	v.mu.Lock()
	if v.cache == nil {
		v.cache = map[string]*parsed{}
	}
	cached := v.cache[k.RunID]
	v.mu.Unlock()
	if closed && cached != nil {
		return cached, nil
	}
	evs, err := v.In.History(ctx, k.ID, k.RunID)
	if err != nil {
		return nil, nil
	}
	p := walk(k.ID, evs)
	var d *workflowservice.DescribeWorkflowExecutionResponse
	if closed {
		v.mu.Lock()
		v.cache[k.RunID] = &p
		v.mu.Unlock()
	} else if d, err = v.In.Describe(ctx, k.ID, k.RunID); err != nil {
		d = nil
	}
	return &p, d
}

func statusName(s enumspb.WorkflowExecutionStatus) string { return s.String() }
