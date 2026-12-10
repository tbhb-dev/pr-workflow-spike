// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSetRoutesAndLogs(t *testing.T) {
	var buf bytes.Buffer
	s, err := Load(&buf)
	if err != nil {
		t.Fatal(err)
	}
	sr := tracetest.NewSpanRecorder()
	tp := trace.NewTracerProvider(trace.WithSpanProcessor(sr))
	ctx, span := tp.Tracer("t").Start(context.Background(), "s")
	d, err := s.Decide(ctx, KindTier, map[string]any{"paths": []any{"docs/a.md"}, "additions": 1.0})
	if err != nil || d.Outcome != OutcomeTier0 {
		t.Fatalf("tier: %+v %v", d, err)
	}
	if _, err := s.Decide(ctx, KindMerge, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	span.End()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines: %q", buf.String())
	}
	var l map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &l); err != nil {
		t.Fatal(err)
	}
	if l["engine"] != "rego" || l["kind"] != "tier" || l["outcome"] != "tier0" || len(l["input_hash"].(string)) != 64 || l["reasons"] == nil {
		t.Errorf("tier line: %v", l)
	}
	if json.Unmarshal([]byte(lines[1]), &l); l["engine"] != "cedar" || l["outcome"] != "deny" {
		t.Errorf("merge line: %v", l)
	}
	ev := sr.Ended()[0].Events()
	if len(ev) != 2 || ev[0].Name != "policy.decision" {
		t.Fatalf("span events: %+v", ev)
	}
}

func TestSetErrorIsLoggedAndReturned(t *testing.T) {
	var buf bytes.Buffer
	s, _ := Load(&buf)
	if _, err := s.Decide(context.Background(), KindTier, map[string]any{"paths": "x"}); err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(buf.String(), `"error"`) {
		t.Errorf("log: %q", buf.String())
	}
}

// A PR touching policy/ is never tier 0, however small and whatever else it touches.
func TestPolicyPathsAreNeverTier0(t *testing.T) {
	s, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]any{
		{"policy/rego/tier.rego"}, {"docs/a.md", "policy/cedar/merge.cedar"},
		{"factory/loop-worker/internal/policy/rego/tier.rego"}, {"docs/policy/x.md"}, {"x.cedar"},
	} {
		d, err := s.Decide(context.Background(), KindTier, map[string]any{"paths": paths, "additions": 1.0})
		if err != nil || d.Outcome != OutcomeModelReview {
			t.Errorf("%v: %+v %v", paths, d, err)
		}
	}
}
