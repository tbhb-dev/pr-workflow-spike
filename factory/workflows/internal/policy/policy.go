// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import "context"

// ActivityName is the Decide activity, on the workflows-policy queue.
const ActivityName = "Decide"

// Outcome is allow, ask or deny.
type Outcome string

const (
	Allow Outcome = "allow"
	Ask   Outcome = "ask"
	Deny  Outcome = "deny"
)

// Action is one name in the policy vocabulary.
type Action string

// A first sample of actions. The rest come with each workflow's policies.
const (
	AdmitIssue  Action = "AdmitIssue"
	AdmitPR     Action = "AdmitPR"
	MergePR     Action = "MergePR"
	HandleFault Action = "HandleFault"
	ReleaseHold Action = "ReleaseHold"
)

// Ref names a principal or resource, such as Ref{"PR", "owner/repo#52"}.
type Ref struct{ Type, ID string }

// Request is what a workflow asks.
type Request struct {
	Principal Ref
	Action    Action
	Resource  Ref
	Attrs     map[Ref]map[string]any
	Approvers []string
	Context   any
	Changed   []string
}

// Reason is the @id and @reason of a policy that decided.
type Reason struct{ ID, Text string }

// Decision is the answer and its obligations.
type Decision struct {
	Outcome        Outcome
	AskRole        string
	ReviewTier     int
	ExcludeFamily  []string
	IndependentRun string
	Disposition    string // report_owner or incident
	Reasons        []Reason
	PathClasses    []string
	PolicyRev      string
}

// Decider is the Decide activity.
type Decider interface {
	Decide(ctx context.Context, r Request) (Decision, error)
}
