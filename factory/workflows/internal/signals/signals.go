// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package signals

import "context"

// Signal names that go through SignalWithStart.
const (
	Attach             = "attach"
	LinkPR             = "link_pr"
	RecheckDependency  = "recheck_dependency"
	RecheckChild       = "recheck_child"
	ContinueMovedIssue = "continue_moved_issue"
	RaiseIncident      = "raise_incident"
)

// Target is a workflow to signal, started with StartArgs when absent.
type Target struct {
	WorkflowID   string
	WorkflowType string
	StartArgs    any
	Signal       string
	Payload      any
}

// Starter is the SignalWithStart activity, on the workflows-start queue.
type Starter interface {
	SignalWithStart(ctx context.Context, t Target) error
}
