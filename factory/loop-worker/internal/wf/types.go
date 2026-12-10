// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package wf holds the names and payloads that workflows and activities share. Workflows reach
// activities by name, so the workflow package never imports the activity package.
package wf

import "time"

// Activity names.
const (
	ActReadPR             = "ReadPR"
	ActPlaceRun           = "PlaceRun"
	ActClaimHost          = "ClaimHost"
	ActRunHarness         = "RunHarness"
	ActRunStep            = "RunStep"
	ActEnsureWS           = "EnsureWorkspace"
	ActRelease            = "ReleaseHost"
	ActMergePR            = "MergePR"
	ActRerunCI            = "RerunCI"
	ActListOpenPRs        = "ListOpenPRs"
	ActSignalPR           = "SignalPR"
	ActComment            = "Comment"
	ActReadReview         = "ReadReview"
	ActReconcileReview    = "ReconcileReview"
	ActPostReview         = "PostReview"
	ActRecordApply        = "RecordApplied"
	ActReadIssue          = "ReadIssue"
	ActOpenPR             = "OpenPR"
	ActClassifyFailedJobs = "ClassifyFailedJobs"
	ActCheckMergeable     = "CheckMergeable"
	ActReadMainCI         = "ReadMainCI"
	ActCloseIssue         = "CloseIssue"
	// Policy decisions (activities, so the engines never run inside a workflow).
	ActDecideTier   = "DecideTier"
	ActApproveTier0 = "ApproveTier0"
	ActDecideMerge  = "DecideMerge"
	ActDecideRerun  = "DecideRerun"
	// Intake and liveness.
	ActEnsureAdmission = "EnsureAdmission"
	ActAlive           = "AliveWorkflows"
)

// Signal and update names.
const (
	SigEvent       = "event"
	SigReleaseSlot = "release_slot"
	SigAgent       = "agent"
	// Intake: an Intake workflow asks the repo's Admission workflow for a build slot and is told when it has one.
	SigAdmitEnqueue  = "admit_enqueue"
	SigAdmitWithdraw = "admit_withdraw"
	SigAdmitDone     = "admit_done"
	SigAdmitted      = "admitted"
	SigIntakeCancel  = "intake_cancel"
	UpdReserve       = "reserve"
	QueryState       = "state"
)

// Search attributes the spike registers on the dev server.
const (
	SAStage = "TbhbStage"
	SAPR    = "TbhbPR"
	SARepo  = "TbhbRepo"
	SALoop  = "TbhbLoop"
)

// Event is what the NATS consumer hands a workflow: one GitHub delivery, reduced.
type Event struct {
	Traceparent string `json:"traceparent,omitempty"` // the webhook span that started this step
	DeliveryID  string `json:"delivery_id"`
	Event       string `json:"event"`
	Action      string `json:"action"`
	Repo        string `json:"repo"`
	PR          int    `json:"pr"`
	HeadSHA     string `json:"head_sha"`
	Branch      string `json:"branch"`
	Issue       int    `json:"issue"`
	Label       string `json:"label,omitempty"` // issues and PRs: the label a labeled or unlabeled delivery is about
	// Reason is why a PR was dequeued (pull_request) or a merge group destroyed. Conclusion and RunID describe a
	// check or workflow run; for a merge group's, Branch is the queue ref.
	Reason     string `json:"reason,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	RunID      int64  `json:"run_id,omitempty"`
}

// PRState is what ReadPR returns.
type PRState struct {
	Number         int
	Open           bool
	Merged         bool
	Draft          bool
	HeadSHA        string
	HeadRef        string
	BaseRef        string
	MergeableState string // clean, dirty, behind, blocked, unstable, unknown
	ReviewDecision string
	ApprovedAtHead bool // an APPROVED review whose commit is the head
	BlockedAtHead  bool // a CHANGES_REQUESTED review whose commit is the head
	InQueue        bool
	MergeSHA       string // the merge commit on main, once merged
	Issue          int    // the issue the PR body references ("Refs #N"), or 0
	CI             string // none, pending, success, failure
	FailedSummary  string
}

// Profile names a kind of run.
type Profile string

const (
	ProfileBuild     Profile = "build"
	ProfileFix       Profile = "fix"
	ProfileReview    Profile = "review"
	ProfileBaseMerge Profile = "base-merge"
	ProfileProbe     Profile = "probe"
)

// RunInput is the input of a run child. Key is the run key: the same key never runs twice.
type RunInput struct {
	Key     string
	Repo    string
	Profile Profile
	Branch  string // the branch the run works on, or reviews
	Brief   string
	Issue   int
	PR      int
	Probe   time.Duration // probe only: how long the step sleeps
	// PreferHost names the host to try first (the one whose workspace holds the branch).
	PreferHost string
}

// RunResult is a run child's outcome.
type RunResult struct {
	Key        string
	Host       string // the host that claimed the slot
	ClaimedBy  string // "claim queue" or "class queue"
	Launch     string // the agent run's launch name, if an agent run
	Branch     string
	ExitCode   string
	Ended      bool
	OK         bool
	Detail     string
	Rebuilt    bool // the workspace was rebuilt from the branch on this host
	Attempts   int
	HostLosses int
	// Launched is false when the agent never started (F17): such a run is not a spent fix or review.
	Launched    bool
	LaunchError string // set when the launch was refused for good (non-retryable)
	Quota       bool   // the run ended on a provider usage limit (F18)
	Account     string
	Verdict     string // set by the PR workflow when an agent verdict ended the run early
	VerdictNote string // the review text the agent sent with its verdict
}

// ClaimRequest and ClaimReply are the claim activity's contract.
type ClaimRequest struct {
	Key, Branch string
}
type ClaimReply struct {
	Host string
}

// HarnessRequest is RunHarness's input.
type HarnessRequest struct {
	Key     string
	Repo    string
	Profile Profile
	Branch  string
	Brief   string
	PR      int
	Name    string // the launch name, derived from Key by the workflow
	Hosts   []string
}
type HarnessReply struct {
	Name     string
	Host     string
	ExitCode string
	Raw      string
	Branch   string
	// Launched is true once the agent run exists (this call started it, or an earlier attempt did).
	Launched    bool   `json:"launched"`
	LaunchError string `json:"launch_error,omitempty"`
	// Quota is true when the run ended because the provider's usage limit was hit (F18).
	Quota   bool   `json:"quota"`
	Account string `json:"account,omitempty"` // the Claude account the run used
}

// Error type strings activities return and workflows react to.
const (
	ErrLaunchRefused   = "launch_refused"  // non-retryable: a bad request, not a busy host
	ErrAllHostsRefused = "AllHostsRefused" // retryable: every host was busy
)

// Verdict kinds an agent reports. approve is GO, request-changes is BLOCK.
const (
	VerdictApprove        = "approve"
	VerdictRequestChanges = "request-changes"
)

// DedupeKey names one event: its type, the id the source gave it (a review id, a check run id, an agent run key)
// and the head SHA it is about. A workflow keeps the keys it has applied and ignores a repeat.
func DedupeKey(event, sourceID, head string) string { return event + ":" + sourceID + "@" + head }

// ReviewReconcile is what ReconcileReview reads from GitHub: the latest verdict-bearing review at a head.
type ReviewReconcile struct {
	Found    bool
	ReviewID int64
	Verdict  string // VerdictApprove or VerdictRequestChanges
	Note     string
	Seen     string // what the read saw, for the escalation message
}

// StepRequest is a command run on the claimed host, inside the branch's workspace.
type StepRequest struct {
	Key    string
	Repo   string
	Branch string
	Kind   string // "probe" or "base-merge"
	Sleep  time.Duration
}
type StepReply struct {
	Host    string
	Rebuilt bool
	Output  string
	Head    string
}

// Reserve is the cap singleton's update.
type ReserveRequest struct{ Key string }
type ReserveReply struct {
	Granted bool
	Held    int
}

// AgentSignal is what an agent run reports to its PR workflow through the agent API.
type AgentSignal struct {
	Run  string `json:"run"`  // the run key the report came from
	Kind string `json:"kind"` // progress, ready-for-review, fix-pushed, needs-human, approve, request-changes
	Note string `json:"note,omitempty"`
	// The caller's identity, set by the service from the authenticated run, never by the caller.
	RunID    string `json:"run_id,omitempty"`   // the run's launch name
	Identity string `json:"identity,omitempty"` // its SPIFFE ID
	Step     string `json:"step,omitempty"`     // the step the run belongs to (fix, review, ...)
	Attempt  int    `json:"attempt,omitempty"`
}

// IssueInfo is what ReadIssue returns: enough for Intake to decide whether the issue is still Ready.
type IssueInfo struct {
	Title  string
	Body   string
	Open   bool
	Labels []string
}

// LabelRestart on a PR starts a new PR workflow execution after the last one ended.
const LabelRestart = "restart"

// LabelReady is the label that makes an issue Ready; the Intake trigger.
const LabelReady = "ready"

// AdmitEntry is one issue waiting for a build slot. Prio is 0 (most urgent) to 3; Seq is the order it
// arrived in, which breaks ties.
type AdmitEntry struct {
	Issue int
	Prio  int
	Seq   int
}

// JobClass is the classification of one failed job (activity ClassifyFailedJobs).
type JobClass struct {
	JobID      int64
	Job        string
	Class      string
	Rerunnable bool
	Rule       string
	Evidence   string
}

// MainJob is one failed job of main's CI at the merge commit, with the evidence the rerun and attribution
// decisions need (activity ReadMainCI).
type MainJob struct {
	JobClass
	RunID   int64
	PrevRed bool // the same job was red on the commit before the merge
	Flaky   bool // the job's own history on main shows it failing then passing on one commit
}

// MainState is main's CI at a merged PR's merge commit. CI is none, pending, success or failure.
type MainState struct {
	SHA  string
	Prev string
	CI   string
	Jobs []MainJob // the failed jobs, when CI is failure
}

// MergeCheckRequest is CheckMergeable's input: the PR's head against the base branch a push just moved.
type MergeCheckRequest struct {
	Repo    string
	PR      int
	BaseRef string
	HeadSHA string
}

// MergeCheck is what CheckMergeable returns. Skipped means the PR's changed paths do not overlap the paths
// the base changed since the merge base, so no merge was tried.
type MergeCheck struct {
	Skipped  bool
	Conflict bool
	Files    []string // the conflicting paths
}

// TierDecision is the tier policy's answer for a PR at a head. Outcome is "tier0" or "model_review"; Policy is
// the deciding policy ids, joined.
type TierDecision struct {
	Outcome string
	Policy  string
}

// MergeQuery is what the merge policy is asked before MergePR. Review fields are empty for a tier 0 PR.
type MergeQuery struct {
	Head, CIConclusion, CIHead             string
	MakerRunID, MakerModel                 string
	ReviewVerdict, ReviewHead, ReviewRunID string
	ReviewModel                            string
	Tier0                                  bool
	AppApprovedHead                        string
}

// RerunQuery is one failed job put to the rerun policy. Class is the CI classifier's class.
type RerunQuery struct {
	Job           string
	Class         string
	PriorAttempts int
	MainSameClass int
	OnMain        bool
}

// PolicyResult is a policy's answer in a form a workflow can record. An error from the engine is a deny with
// the error as the reason.
type PolicyResult struct {
	Allow   bool
	Outcome string
	Reason  string
}
