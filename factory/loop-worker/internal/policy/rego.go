// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
	"github.com/open-policy-agent/opa/v1/topdown"
)

// The policy files are embedded from a package-local copy, because go:embed cannot reach policy/rego/ at the
// repository root from this module. TestRegoEmbeddedMatchesRepoPolicies keeps the copy identical.
//
//go:embed rego/*.rego rego/*.json
var regoEmbedded embed.FS

// Rego is the Rego engine on OPA's Go SDK: one prepared query per kind, evaluated in-process. The rerun class
// table is a data document in the store, not part of the policy.
type Rego struct {
	queries map[Kind]rego.PreparedEvalQuery
}

// NewRego loads the embedded policies.
func NewRego() (*Rego, error) {
	sub, err := fs.Sub(regoEmbedded, "rego")
	if err != nil {
		return nil, err
	}
	return NewRegoFS(sub)
}

// NewRegoFS loads <kind>.rego for every kind, plus rerun_data.json as the data document, from the root of fsys.
// A policy that does not compile fails the load.
func NewRegoFS(fsys fs.FS) (*Rego, error) {
	raw, err := fs.ReadFile(fsys, "rerun_data.json")
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("rerun_data.json: %w", err)
	}
	e := &Rego{queries: map[Kind]rego.PreparedEvalQuery{}}
	var errs []error
	for _, k := range Kinds {
		src, err := fs.ReadFile(fsys, string(k)+".rego")
		if err != nil {
			return nil, err
		}
		q, err := prepare(k, string(k)+".rego", string(src), inmem.NewFromObject(data))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s.rego: %w", k, err))
			continue
		}
		e.queries[k] = q
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return e, nil
}

func prepare(k Kind, name, src string, store storage.Store) (rego.PreparedEvalQuery, error) {
	query := "data." + string(k) + ".decision"
	if k == KindRerun {
		query = "data.rerun.matches"
	}
	return rego.New(rego.Query(query), rego.Module(name, src), rego.Store(store), rego.Strict(true)).PrepareForEval(context.Background())
}

// Name implements Engine.
func (e *Rego) Name() string { return "rego" }

// Decide implements Engine.
func (e *Rego) Decide(ctx context.Context, k Kind, in map[string]any) (Decision, error) {
	return e.decide(ctx, k, in, nil)
}

// Explain evaluates like Decide and also returns OPA's evaluation trace: every rule entered, every expression
// that failed. Cedar has no equivalent.
func (e *Rego) Explain(ctx context.Context, k Kind, in map[string]any) (Decision, string, error) {
	tr := topdown.NewBufferTracer()
	d, err := e.decide(ctx, k, in, tr)
	if err != nil {
		return Decision{}, "", err
	}
	var b bytes.Buffer
	topdown.PrettyTrace(&b, *tr)
	return d, b.String(), nil
}

func (e *Rego) decide(ctx context.Context, k Kind, in map[string]any, tr *topdown.BufferTracer) (Decision, error) {
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	q, ok := e.queries[k]
	if !ok {
		return Decision{}, fmt.Errorf("unknown policy kind %q", k)
	}
	r := &reader{m: in}
	norm := normalize(k, r)
	if r.err == nil && k == KindRerun {
		r.err = checkRerun(norm)
	}
	if r.err != nil {
		return Decision{}, r.err
	}
	opts := []rego.EvalOption{rego.EvalInput(norm)}
	if tr != nil {
		opts = append(opts, rego.EvalQueryTracer(tr))
	}
	start := time.Now()
	rs, err := q.Eval(ctx, opts...)
	if err != nil {
		return Decision{}, err
	}
	if len(rs) != 1 || len(rs[0].Expressions) != 1 {
		return Decision{}, fmt.Errorf("%s policy produced no decision", k)
	}
	var allow bool
	var outcome string
	var reasons []string
	if k == KindRerun {
		allow, outcome, reasons, err = rerunDecision(rs[0].Expressions[0].Value)
	} else {
		allow, outcome, reasons, err = plainDecision(rs[0].Expressions[0].Value)
	}
	if err != nil {
		return Decision{}, err
	}
	return finish(e.Name(), k, in, start, allow, outcome, reasons), nil
}

func plainDecision(v any) (bool, string, []string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return false, "", nil, fmt.Errorf("decision is %T, want an object", v)
	}
	allow, _ := m["allow"].(bool)
	outcome, _ := m["outcome"].(string)
	rs, _ := m["reasons"].([]any)
	var reasons []string
	for _, r := range rs {
		reasons = append(reasons, fmt.Sprint(r))
	}
	return allow, outcome, reasons, nil
}

// rerunDecision reduces the matched {outcome, id} set to one outcome, as the Cedar engine does: none matched
// is an incident, more than one outcome is an error because the policies must be mutually exclusive.
func rerunDecision(v any) (bool, string, []string, error) {
	set, _ := v.([]any)
	var outcomes, ids []string
	for _, e := range set {
		m, _ := e.(map[string]any)
		o, _ := m["outcome"].(string)
		id, _ := m["id"].(string)
		if !slices.Contains(outcomes, o) {
			outcomes = append(outcomes, o)
		}
		ids = append(ids, id)
	}
	switch len(outcomes) {
	case 0:
		return false, OutcomeIncident, []string{"no_policy_matched"}, nil
	case 1:
		slices.Sort(ids)
		return outcomes[0] == OutcomeRerun, outcomes[0], ids, nil
	}
	slices.Sort(outcomes)
	return false, "", nil, fmt.Errorf("rerun policies are ambiguous: %s", strings.Join(outcomes, ", "))
}

func checkRerun(in map[string]any) error {
	if s := in["source"]; s != "rule" && s != "model" {
		return fmt.Errorf("input \"source\" must be rule or model, got %q", s)
	}
	if c := in["confidence"].(float64); c < 0 || c > 1 || math.IsNaN(c) {
		return fmt.Errorf("input \"confidence\" must be within 0..1, got %v", c)
	}
	return nil
}

// normalize reads the typed fields of a kind, so the Rego policies see every key with the zero value for a
// missing one, and the same malformed inputs are errors as in the Cedar engine.
func normalize(k Kind, r *reader) map[string]any {
	strs := func(keys ...string) map[string]any {
		m := map[string]any{}
		for _, key := range keys {
			m[key] = r.str(key)
		}
		return m
	}
	switch k {
	case KindAuthz:
		m := strs("action", "principal", "run_branch", "run_head_sha", "branch", "head_sha")
		m["run_pr"], m["pr"] = r.count("run_pr"), r.count("pr")
		return m
	case KindTier:
		labels := r.strs("labels")
		if labels == nil {
			labels = []string{}
		}
		paths := r.strs("paths")
		if paths == nil {
			paths = []string{}
		}
		return map[string]any{"paths": paths, "labels": labels, "additions": r.count("additions"), "deletions": r.count("deletions")}
	case KindMerge:
		m := strs("head_sha", "ci_conclusion", "ci_head_sha", "maker_run_id", "maker_model", "review_verdict",
			"review_head_sha", "review_run_id", "review_model", "app_approved_head_sha")
		m["tier0"] = r.boolean("tier0")
		return m
	case KindRerun:
		m := strs("class", "source")
		m["confidence"], m["prior_attempts"] = r.float("confidence"), r.count("prior_attempts")
		m["main_same_class"], m["on_main"] = r.count("main_same_class"), r.boolean("on_main")
		return m
	}
	return nil
}

func init() { Register(func() (Engine, error) { return NewRego() }) }
