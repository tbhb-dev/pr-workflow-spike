// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package router turns one event into the Temporal calls B describes. PR lifecycle events
// signal-with-start the PR workflow; other PR events signal it if it exists; repo-level events go to the
// repo router workflow; a labelled issue starts a build.
package router

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// Router holds what a routing decision needs.
type Router struct {
	TC     client.Client
	T      config.Timeouts
	Hosts  []string
	Class  string
	RunCap int // builds admitted at once
}

// edited carries a base change (a stack layer retargeted to main), which the PR workflow must see.
var lifecycle = map[string]bool{"opened": true, "reopened": true, "synchronize": true, "ready_for_review": true, "closed": true, "labeled": true, "edited": true}

var repoLevel = map[string]bool{"merge_group": true, "workflow_run": true, "check_suite": true, "push": true}

// Handle routes one event and returns a short description of what it did. A nil error means every
// Temporal call it needed returned; the caller may then ack.
func (r *Router) Handle(ctx context.Context, ev wf.Event) (string, error) {
	switch {
	case ev.Event == "pull_request" || ev.Event == "pull_request_review" || ev.Event == "issue_comment" || ev.Event == "check_run" || ev.Event == "check_suite" || ev.Event == "workflow_run" || ev.Event == "merge_group":
		if ev.PR > 0 && (ev.Event != "pull_request" || strings.HasPrefix(ev.Branch, "agent/")) {
			return r.toPR(ctx, ev)
		}
	case ev.Event == "issues" && ev.Issue > 0:
		return r.issue(ctx, ev)
	}
	if repoLevel[ev.Event] {
		return r.toRouter(ctx, ev)
	}
	return "ignored", nil
}

// restartRequested starts a PR workflow after the last execution ended: the restart label on the PR (it needs
// triage rights) or a reopened PR. A comment cannot, as it carries neither the branch nor a trusted author.
func restartRequested(ev wf.Event) bool {
	return ev.Event == "pull_request" && (ev.Action == "reopened" || (ev.Action == "labeled" && ev.Label == wf.LabelRestart))
}

func (r *Router) toPR(ctx context.Context, ev wf.Event) (string, error) {
	id := workflows.PRID(ev.Repo, ev.PR)
	restart := restartRequested(ev)
	if restart || (ev.Event == "pull_request" && lifecycle[ev.Action]) {
		// Only a restart may start a second execution; any other lifecycle event signals a running one, starts
		// the first, and is refused once the workflow has ended.
		reuse := enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE
		if restart {
			reuse = enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE
		}
		_, err := r.TC.SignalWithStartWorkflow(ctx, id, wf.SigEvent, ev, client.StartWorkflowOptions{
			ID: id, TaskQueue: "loops",
			WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
			WorkflowIDReusePolicy:    reuse,
		}, workflows.PR, workflows.PRInput{Repo: ev.Repo, PR: ev.PR, T: r.T, Hosts: r.Hosts, Class: r.Class})
		var started *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) {
			return "finished " + id + " (not restarted)", nil
		}
		return "signal_with_start " + id, err
	}
	err := r.TC.SignalWorkflow(ctx, id, "", wf.SigEvent, ev)
	var nf *serviceerror.NotFound
	if errors.As(err, &nf) {
		return "no workflow " + id, nil
	}
	return "signal " + id, err
}

func (r *Router) toRouter(ctx context.Context, ev wf.Event) (string, error) {
	id := workflows.RouterID(ev.Repo)
	_, err := r.TC.SignalWithStartWorkflow(ctx, id, wf.SigEvent, ev, client.StartWorkflowOptions{
		ID: id, TaskQueue: "loops-github",
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
	}, workflows.Router, ev.Repo, []string(nil))
	return "signal_with_start " + id, err
}

// issue is the Intake trigger. An issue becoming Ready (opened or reopened with the label, or the label added)
// starts or signals its Intake workflow; the label removed or the issue closed cancels it.
func (r *Router) issue(ctx context.Context, ev wf.Event) (string, error) {
	id := workflows.IntakeID(ev.Repo, ev.Issue)
	ready := (ev.Action == "labeled" && ev.Label == wf.LabelReady) ||
		((ev.Action == "opened" || ev.Action == "reopened") && ev.Branch == wf.LabelReady)
	switch {
	case ready:
		attempt := 1
		if n, err := strconv.Atoi(os.Getenv("SPIKE_BUILD_ATTEMPT")); err == nil && n > 0 {
			attempt = n // a rerun of a build the first attempt of which failed to publish
		}
		in := workflows.IntakeInput{Repo: ev.Repo, Issue: ev.Issue, Attempt: attempt, T: r.T, Hosts: r.Hosts, Class: r.Class, Max: r.RunCap}
		// A second Ready event while the Intake runs is a no-op (the same ID is not started twice); one after it
		// ended starts a new Intake.
		_, err := r.TC.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
			ID: id, TaskQueue: "loops", WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		}, workflows.Intake, in)
		var started *serviceerror.WorkflowExecutionAlreadyStarted
		if errors.As(err, &started) {
			return "already started " + id, nil
		}
		return "start " + id, err
	case (ev.Action == "unlabeled" && ev.Label == wf.LabelReady) || ev.Action == "closed":
		reason := ev.Action
		if ev.Action == "unlabeled" {
			reason = "the ready label was removed"
		} else {
			reason = "the issue was closed"
		}
		err := r.TC.SignalWorkflow(ctx, id, "", wf.SigIntakeCancel, reason)
		var nf *serviceerror.NotFound
		if errors.As(err, &nf) {
			return "no intake " + id, nil
		}
		return "cancel " + id, err
	}
	return "ignored", nil
}
