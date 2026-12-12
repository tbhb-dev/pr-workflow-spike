// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package runs

import "context"

// Request asks the run service for a run.
type Request struct{ Profile, Prompt string }

// Launched names a started run.
type Launched struct{ ID string }

// Record is a finished run.
type Record struct{ ID, Outcome string }

// Profile says what output a run must leave.
type Profile struct{ Name string }

// The output states.
const (
	OutputMet    = "met"
	OutputUnmet  = "unmet"
	OutputBroken = "broken"
)

// Output is the output check result with its evidence.
type Output struct{ State, Evidence string }

// Activities: LaunchRun and AwaitRun run on workflows-runs, CheckRunOutput on workflows-checks.
type Activities interface {
	LaunchRun(ctx context.Context, r Request) (Launched, error)
	AwaitRun(ctx context.Context, l Launched) (Record, error)
	CheckRunOutput(ctx context.Context, r Record, p Profile) (Output, error)
}
