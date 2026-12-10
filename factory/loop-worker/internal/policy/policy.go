// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package policy is the policy-engine contract: four decisions the service makes from plain JSON-shaped
// inputs, and the Engine interface every implementation (Cedar here, Rego in part 2) satisfies.
// Inputs per kind are documented in docs/policy-eval.md.
package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Kind names one of the four policies.
type Kind string

const (
	KindAuthz Kind = "authz"
	KindTier  Kind = "tier"
	KindMerge Kind = "merge"
	KindRerun Kind = "rerun"
)

// Kinds lists every kind.
var Kinds = []Kind{KindAuthz, KindTier, KindMerge, KindRerun}

// Outcomes of the rerun policy; the other kinds use allow/deny and tier0/model_review.
const (
	OutcomeRerun       = "rerun"
	OutcomeFixRun      = "fix_run"
	OutcomeFixForward  = "fix_forward"
	OutcomeIncident    = "incident"
	OutcomeNone        = "none"
	OutcomeAllow       = "allow"
	OutcomeDeny        = "deny"
	OutcomeTier0       = "tier0"
	OutcomeModelReview = "model_review"
)

// ReasonDefault is the reason when no policy matched and the engine's default decided.
const ReasonDefault = "default"

// Decision is one engine's answer.
type Decision struct {
	Allow   bool        `json:"allow"`   // for tier: tier 0; for rerun: the job may be rerun
	Outcome string      `json:"outcome"` // see the Outcome constants
	Reasons []string    `json:"reasons"` // ids of the policies that decided
	Log     DecisionLog `json:"log"`
}

// DecisionLog is the audit record of one decision.
type DecisionLog struct {
	Engine    string   `json:"engine"`
	Kind      Kind     `json:"kind"`
	InputHash string   `json:"input_hash"` // sha256 of the input's JSON encoding (map keys sorted)
	Outcome   string   `json:"outcome"`
	Reasons   []string `json:"reasons"`
	EvalNS    int64    `json:"eval_ns"` // evaluation time, excluding hashing
}

// Engine decides a kind from its input.
type Engine interface {
	Name() string
	Decide(ctx context.Context, k Kind, in map[string]any) (Decision, error)
}

// finish fills the log and wraps the result. start is when evaluation began.
func finish(engine string, k Kind, in map[string]any, start time.Time, allow bool, outcome string, reasons []string) Decision {
	d := time.Since(start)
	if len(reasons) == 0 {
		reasons = []string{ReasonDefault}
	}
	b, _ := json.Marshal(in) // a map decoded from JSON always marshals
	sum := sha256.Sum256(b)
	return Decision{
		Allow: allow, Outcome: outcome, Reasons: reasons,
		Log: DecisionLog{Engine: engine, Kind: k, InputHash: hex.EncodeToString(sum[:]), Outcome: outcome, Reasons: reasons, EvalNS: d.Nanoseconds()},
	}
}

var registry []func() (Engine, error)

// Register adds an engine factory. Engines register from init, so the shared case table runs against every
// engine linked into the test binary.
func Register(f func() (Engine, error)) { registry = append(registry, f) }

// Engines builds every registered engine.
func Engines() ([]Engine, error) {
	out := make([]Engine, 0, len(registry))
	for _, f := range registry {
		e, err := f()
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}
