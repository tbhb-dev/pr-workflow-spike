// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Split is the engine each kind runs on, per the recommendation in docs/policy-eval.md: Cedar for the
// integrity decisions (authz, merge), Rego for the ones that aggregate or carry data (tier, rerun).
var Split = map[Kind]string{KindAuthz: "cedar", KindMerge: "cedar", KindTier: "rego", KindRerun: "rego"}

// Set is the service's policy: one engine per kind, every decision logged. It is an Engine itself.
type Set struct {
	engines map[Kind]Engine
	mu      sync.Mutex
	out     io.Writer // decision log, one JSON line per decision; nil discards
	now     func() time.Time
}

// Load builds the engines from the embedded policy files and returns the Set. Any file that does not load or
// validate is an error, so a service that cannot read its policy does not start (fail closed). Decision lines
// are written to out.
func Load(out io.Writer) (*Set, error) {
	cedar, err := NewCedar()
	if err != nil {
		return nil, fmt.Errorf("cedar policy: %w", err)
	}
	rego, err := NewRego()
	if err != nil {
		return nil, fmt.Errorf("rego policy: %w", err)
	}
	byName := map[string]Engine{cedar.Name(): cedar, rego.Name(): rego}
	s := &Set{engines: map[Kind]Engine{}, out: out, now: time.Now}
	for _, k := range Kinds {
		s.engines[k] = byName[Split[k]]
	}
	return s, nil
}

// Name implements Engine.
func (s *Set) Name() string { return "policy" }

// Decide implements Engine: it routes the kind to its engine, logs the decision as a JSON line and as an event
// on the span in ctx. An error is logged too and returned; callers treat an error as a deny.
func (s *Set) Decide(ctx context.Context, k Kind, in map[string]any) (Decision, error) {
	e, ok := s.engines[k]
	if !ok {
		return Decision{}, fmt.Errorf("unknown policy kind %q", k)
	}
	d, err := e.Decide(ctx, k, in)
	s.record(ctx, k, e.Name(), d, err)
	return d, err
}

func (s *Set) record(ctx context.Context, k Kind, engine string, d Decision, err error) {
	line := map[string]any{"event": "policy.decision", "ts": s.now().UTC().Format(time.RFC3339Nano), "engine": engine, "kind": k}
	attrs := []attribute.KeyValue{attribute.String("policy.engine", engine), attribute.String("policy.kind", string(k))}
	if err != nil {
		line["error"] = err.Error()
		attrs = append(attrs, attribute.String("policy.error", err.Error()))
	} else {
		l := d.Log
		line["input_hash"], line["outcome"], line["reasons"], line["eval_ns"] = l.InputHash, l.Outcome, l.Reasons, l.EvalNS
		attrs = append(attrs, attribute.String("policy.input_hash", l.InputHash), attribute.String("policy.outcome", l.Outcome),
			attribute.StringSlice("policy.reasons", l.Reasons), attribute.Int64("policy.eval_ns", l.EvalNS))
	}
	trace.SpanFromContext(ctx).AddEvent("policy.decision", trace.WithAttributes(attrs...))
	if s.out == nil {
		return
	}
	b, _ := json.Marshal(line) // strings, numbers and a string slice always marshal
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}
