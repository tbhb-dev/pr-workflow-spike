// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package wf

// PR stacks: the names and payloads the stack workflow, the PR workflow and their activities share.

// Activity names.
const (
	ActSizeOf           = "SizeOf"
	ActPlanLayers       = "PlanLayers"
	ActPushLayer        = "PushLayer"
	ActOpenLayerPR      = "OpenLayerPR"
	ActRetargetPR       = "RetargetPR"
	ActClosePR          = "ClosePR"
	ActBindLayer        = "BindLayer"
	ActSignalStack      = "SignalStack"
	ActRegisterBranch   = "RegisterBranch"
	ActReadRegistration = "ReadRegistration"
	ActBaseFixLayer     = "BaseFixLayer"
	ActContainsCommit   = "ContainsCommit"
	ActPostStatus       = "PostStatus"
)

// Signal names.
const (
	SigStackState     = "stack_state"     // stack -> P: binding, dependency, base fix, supersession
	SigMergePermit    = "merge_permit"    // stack -> P: grant or revoke
	SigLayerState     = "layer_state"     // P -> stack: progress or terminal
	SigSplitRequested = "split_requested" // P -> stack: a late split
)

// ProfileSizing is the sizing review: a read-only, single-shot run on another model than the maker's. Its
// answer is its log (like a triage run): `SIZE: SPLIT` with LAYER lines, or `SIZE: OVERRIDE <reason>`.
const ProfileSizing Profile = "sizing"

// Size gate limits (the design's: 400 added code lines, 1,500 raw added lines).
const (
	SizeCodeLimit = 400
	SizeRawLimit  = 1500
)

// SizeReport is the size gate's reading of base...head.
type SizeReport struct {
	Base, Head string
	Code, Raw  int      // added code lines, added lines of any kind
	Files      []string // "path +added" per changed file
	Over       bool
}

// LayerPlan is one layer of a cut: what it is for and the paths it takes from the pinned head.
type LayerPlan struct {
	ID      string
	Purpose string
	Paths   []string
}

// Layer is the stack's record of one layer.
type Layer struct {
	LayerPlan
	Branch   string
	Base     string // base ref the PR targets
	Commit   string // the planned commit (deterministic)
	Head     string // the PR head as last read
	PR       int
	Bound    bool
	Merged   bool
	Closed   bool
	MergeSHA string
}

// StackState is the stack's message to a layer's PR workflow.
type StackState struct {
	MsgID    string
	Stack    string // the stack workflow ID
	Layer    string
	Index    int // 1-based, bottom first
	Count    int
	Revision int
	Kind     string // bind, dependency, clear, base_fixed, retargeted, supersede
	Base     string
	Goal     string // the stack goal and order, for the reviewer
	Pred     string // the predecessor's branch, for an upper layer
	// base_fixed: the head before and after a clean merge of the predecessor's tip (the approval may carry).
	FromHead, ToHead string
}

// MergePermit grants or revokes the right to queue, for the first unmerged layer only.
type MergePermit struct {
	Stack    string
	Layer    string
	Revision int
	Seq      int
	Grant    bool
	Base     string // the expected default base
}

// LayerState is a PR workflow's report to its stack.
type LayerState struct {
	MsgID    string
	Layer    string
	Revision int
	PR       int
	Kind     string // progress, merged, closed
	Head     string
	Stage    string
	MergeSHA string
}

// SplitRequest is P's late split request.
type SplitRequest struct {
	MsgID  string
	PR     int
	Branch string
	Head   string
	Base   string
	Issue  int
	Cut    []LayerPlan
	Source string // review run key and note excerpt
}

// Registration is the router's record of a branch the stack planned (the spike keeps it in a file store).
type Registration struct {
	Branch   string
	Stack    string
	Layer    string
	PR       int
	State    string // planned, bound, merged, closed, superseded
	Updated  string
	Revision int
}

// Registered reports whether the record names a stack layer.
func (r Registration) Registered() bool { return r.Stack != "" }

// Terminal reports whether the stack has marked the layer finished.
func (r Registration) Terminal() bool {
	return r.State == "merged" || r.State == "closed" || r.State == "superseded"
}
