// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package contracts

// Actor is the principal on every command signal.
type Actor struct {
	Version int
	Type    string // such as "Person"
	ID      string // such as the login
}

// Criterion is one acceptance criterion and its check.
type Criterion struct{ Text, Check string }

// BuildInput starts a build from an issue's Ready revision.
type BuildInput struct {
	Version  int
	Issue    string // owner/repo#n
	K        int
	Criteria []Criterion
}

// Delivered is a PR that merged.
type Delivered struct{ PR, MergeCommit string }

// Undelivered is a part or PR that did not merge, with its actual state: open, draft or closed.
type Undelivered struct{ Part, PR, State, Reason string }

// BuildResult is what a build gives back to its issue.
type BuildResult struct {
	Version     int
	Delivered   []Delivered
	Undelivered []Undelivered
	Fault       string
}

// Attach tells a PR workflow which build and run produced it.
type Attach struct {
	Version     int
	PR          string
	BuildID     string
	RunID       string
	ModelFamily string // or "unknown"
	Criteria    []Criterion
}

// The ends of a PR.
const (
	EndMerged     = "merged"
	EndClosed     = "closed"
	EndFault      = "fault"
	EndHandedBack = "handed_back"
)

// PREnd tells a build how a PR ended. The fields after End hold the detail for that end.
type PREnd struct {
	Version     int
	PR, End     string
	MergeCommit string
	Closer      string
	CloseReason string
	FaultClass  string
	Evidence    string
	Reason      string
}

// LinkPR tells an issue about a PR that links to it.
type LinkPR struct {
	Version int
	PR      string
	Source  string
}

// PreviewStart starts a preview child.
type PreviewStart struct {
	Version   int
	PR, Head  string
	Component string
	Digest    string
}
