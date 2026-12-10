// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/cedar-policy/cedar-go/x/exp/schema"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
)

// The policy files are embedded from a package-local copy, because go:embed cannot reach policy/cedar/ at
// the repository root from this module. TestEmbeddedMatchesRepoPolicies keeps the copy identical.
//
//go:embed cedar/*.cedar cedar/*.cedarschema
var embedded embed.FS

// Cedar is the Cedar engine: policies and a typed schema, validated at load, evaluated in-process.
type Cedar struct {
	set       *cedar.PolicySet
	validator *validate.Validator
	// checkRequests validates every request and its entities against the schema; tests turn it on.
	checkRequests bool
}

// NewCedar loads the embedded policies.
func NewCedar() (*Cedar, error) {
	sub, err := fs.Sub(embedded, "cedar")
	if err != nil {
		return nil, err
	}
	return NewCedarFS(sub)
}

// NewCedarFS loads schema.cedarschema and every *.cedar file in the root of fsys. Each policy needs an @id
// annotation, and each is validated against the schema; a load that fails validation returns the errors.
func NewCedarFS(fsys fs.FS) (*Cedar, error) {
	raw, err := fs.ReadFile(fsys, "schema.cedarschema")
	if err != nil {
		return nil, err
	}
	var sc schema.Schema
	if err := sc.UnmarshalCedar(raw); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	resolved, err := sc.Resolve()
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	v := validate.New(resolved)

	files, err := fs.Glob(fsys, "*.cedar")
	if err != nil {
		return nil, err
	}
	slices.Sort(files)
	set := cedar.NewPolicySet()
	var errs []error
	for _, f := range files {
		doc, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		list, err := cedar.NewPolicyListFromBytes(f, doc)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for i, p := range list {
			id, ok := p.Annotations()["id"]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: policy %d has no @id", f, i))
				continue
			}
			if !set.Add(cedar.PolicyID(id), p) {
				errs = append(errs, fmt.Errorf("%s: duplicate @id %q", f, id))
				continue
			}
			if err := v.Policy(string(id), (*xast.Policy)(p.AST())); err != nil {
				errs = append(errs, fmt.Errorf("%s: %s: %w", f, id, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &Cedar{set: set, validator: v}, nil
}

// Name implements Engine.
func (c *Cedar) Name() string { return "cedar" }

var (
	service = types.NewEntityUID("Service", "loop-worker")
	subject = types.NewEntityUID("Subject", "decision")

	spiffeRE = regexp.MustCompile(`^spiffe://tbhb\.dev/[a-z0-9][a-z0-9._-]{0,62}/run/(build|fix|review)/[a-z0-9][a-z0-9._-]{0,62}$`)
)

func action(name string) types.EntityUID { return types.NewEntityUID("Action", types.String(name)) }

func rec(m types.RecordMap) types.Record { return types.NewRecord(m) }

// ask evaluates one request. Policy errors are bugs in the policies and are returned.
func (c *Cedar) ask(ents types.EntityMap, p types.EntityUID, a string, r types.EntityUID, ctx types.Record) (bool, []string, error) {
	req := cedar.Request{Principal: p, Action: action(a), Resource: r, Context: ctx}
	if c.checkRequests {
		if err := c.validator.Request(req); err != nil {
			return false, nil, fmt.Errorf("request %s: %w", a, err)
		}
		if err := c.validator.Entities(ents); err != nil {
			return false, nil, fmt.Errorf("entities for %s: %w", a, err)
		}
	}
	dec, diag := c.set.IsAuthorized(ents, req)
	if len(diag.Errors) > 0 {
		return false, nil, fmt.Errorf("policy error: %s", diag.Errors[0])
	}
	ids := make([]string, len(diag.Reasons))
	for i, r := range diag.Reasons {
		ids[i] = string(r.PolicyID)
	}
	slices.Sort(ids)
	return dec == cedar.Allow, ids, nil
}

func plain(uid types.EntityUID, attrs types.RecordMap) types.Entity {
	return types.Entity{UID: uid, Attributes: rec(attrs)}
}

// Decide implements Engine.
func (c *Cedar) Decide(ctx context.Context, k Kind, in map[string]any) (Decision, error) {
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	start := time.Now()
	r := &reader{m: in}
	var (
		allow   bool
		outcome string
		reasons []string
		err     error
	)
	switch k {
	case KindAuthz:
		allow, outcome, reasons, err = c.authz(r)
	case KindTier:
		allow, outcome, reasons, err = c.tier(r)
	case KindMerge:
		allow, outcome, reasons, err = c.merge(r)
	case KindRerun:
		allow, outcome, reasons, err = c.rerun(r)
	default:
		return Decision{}, fmt.Errorf("unknown policy kind %q", k)
	}
	if err == nil {
		err = r.err
	}
	if err != nil {
		return Decision{}, err
	}
	return finish(c.Name(), k, in, start, allow, outcome, reasons), nil
}

func allowDeny(ok bool) string {
	if ok {
		return OutcomeAllow
	}
	return OutcomeDeny
}

// authz input: action, principal (SPIFFE run ID), run_pr, run_branch, run_head_sha (what the run is bound
// to), and pr, branch, head_sha (what it asks to touch).
func (c *Cedar) authz(r *reader) (bool, string, []string, error) {
	act, id := r.str("action"), r.str("principal")
	runPR, runBranch, runSHA := r.count("run_pr"), r.str("run_branch"), r.str("run_head_sha")
	pr, branch, sha := r.count("pr"), r.str("branch"), r.str("head_sha")
	if r.err != nil {
		return false, "", nil, nil
	}
	switch act {
	case "report_verdict", "push", "read_review":
	default:
		return false, OutcomeDeny, []string{"unknown_action"}, nil
	}
	m := spiffeRE.FindStringSubmatch(id)
	if m == nil {
		return false, OutcomeDeny, []string{"invalid_principal"}, nil
	}
	run := types.NewEntityUID("Run", types.String(id))
	target := types.NewEntityUID("Target", "target")
	ents := types.EntityMap{
		run: plain(run, types.RecordMap{"spiffe": types.String(id), "kind": types.String(m[1]), "pr": types.Long(runPR),
			"branch": types.String(runBranch), "head_sha": types.String(runSHA)}),
		target: plain(target, types.RecordMap{"pr": types.Long(pr), "branch": types.String(branch), "head_sha": types.String(sha)}),
	}
	ok, ids, err := c.ask(ents, run, act, target, rec(nil))
	return ok, allowDeny(ok), ids, err
}

// tier input: paths, additions, deletions, labels.
func (c *Cedar) tier(r *reader) (bool, string, []string, error) {
	paths, adds, dels, labels := r.strs("paths"), r.count("additions"), r.count("deletions"), r.strs("labels")
	if r.err != nil {
		return false, "", nil, nil
	}
	ents := types.EntityMap{service: plain(service, nil), subject: plain(subject, nil)}
	allDoc, anyNever := true, false
	var reasons []string
	for _, p := range paths {
		uid := types.NewEntityUID("Path", types.String(p))
		ents[uid] = plain(uid, types.RecordMap{"path": types.String(p)})
		doc, _, err := c.ask(ents, service, "path_doc", uid, rec(nil))
		if err != nil {
			return false, "", nil, err
		}
		never, ids, err := c.ask(ents, service, "path_never", uid, rec(nil))
		if err != nil {
			return false, "", nil, err
		}
		allDoc = allDoc && doc
		if never {
			anyNever = true
			for _, id := range ids {
				if !slices.Contains(reasons, id) {
					reasons = append(reasons, id)
				}
			}
		}
	}
	ctx := rec(types.RecordMap{
		"path_count": types.Long(len(paths)), "all_doc_paths": types.Boolean(allDoc), "any_never_paths": types.Boolean(anyNever),
		"lines": types.Long(adds + dels), "needs_model_review": types.Boolean(slices.Contains(labels, "needs-model-review")),
	})
	ok, ids, err := c.ask(ents, service, "tier0", subject, ctx)
	if err != nil {
		return false, "", nil, err
	}
	slices.Sort(reasons)
	reasons = append(reasons, ids...)
	if ok {
		return true, OutcomeTier0, reasons, nil
	}
	return false, OutcomeModelReview, reasons, nil
}

// merge input: head_sha, ci_conclusion, ci_head_sha, maker_run_id, maker_model, review_verdict,
// review_head_sha, review_run_id, review_model, tier0, app_approved_head_sha.
func (c *Cedar) merge(r *reader) (bool, string, []string, error) {
	ctx := rec(types.RecordMap{
		"head_sha": types.String(r.str("head_sha")), "ci_conclusion": types.String(r.str("ci_conclusion")),
		"ci_head_sha":  types.String(r.str("ci_head_sha")),
		"maker_run_id": types.String(r.str("maker_run_id")), "maker_model": types.String(r.str("maker_model")),
		"review_verdict": types.String(r.str("review_verdict")), "review_head_sha": types.String(r.str("review_head_sha")),
		"review_run_id": types.String(r.str("review_run_id")), "review_model": types.String(r.str("review_model")),
		"tier0": types.Boolean(r.boolean("tier0")), "app_approved_head_sha": types.String(r.str("app_approved_head_sha")),
	})
	if r.err != nil {
		return false, "", nil, nil
	}
	ents := types.EntityMap{service: plain(service, nil), subject: plain(subject, nil)}
	ok, ids, err := c.ask(ents, service, "merge", subject, ctx)
	return ok, allowDeny(ok), ids, err
}

var rerunOutcomes = []string{OutcomeRerun, OutcomeFixRun, OutcomeFixForward, OutcomeIncident, OutcomeNone}

// rerun input: class, source ("rule" or "model"), confidence (0..1, used for model), prior_attempts (earlier
// failures of this job on this commit), main_same_class (same-class failures on main), on_main.
func (c *Cedar) rerun(r *reader) (bool, string, []string, error) {
	class, source, conf := r.str("class"), r.str("source"), r.float("confidence")
	prior, main, onMain := r.count("prior_attempts"), r.count("main_same_class"), r.boolean("on_main")
	if r.err != nil {
		return false, "", nil, nil
	}
	if source != "rule" && source != "model" {
		return false, "", nil, fmt.Errorf("input \"source\" must be rule or model, got %q", source)
	}
	if conf < 0 || conf > 1 || math.IsNaN(conf) {
		return false, "", nil, fmt.Errorf("input \"confidence\" must be within 0..1, got %v", conf)
	}
	// Cedar decimals have four fractional digits; truncate so 0.79999 stays below 0.8.
	dec, err := types.NewDecimal(int64(math.Floor(math.Round(conf*1e6)/100)), -4)
	if err != nil {
		return false, "", nil, err
	}
	ctx := rec(types.RecordMap{
		"class": types.String(class), "source": types.String(source), "confidence": dec,
		"prior_attempts": types.Long(prior), "main_same_class": types.Long(main), "on_main": types.Boolean(onMain),
	})
	ents := types.EntityMap{service: plain(service, nil), subject: plain(subject, nil)}
	var won []string
	var reasons []string
	for _, o := range rerunOutcomes {
		ok, ids, err := c.ask(ents, service, "outcome_"+o, subject, ctx)
		if err != nil {
			return false, "", nil, err
		}
		if ok {
			won = append(won, o)
			reasons = ids
		}
	}
	switch len(won) {
	case 0:
		// A gap in the policies must not rerun or fix anything silently.
		return false, OutcomeIncident, []string{"no_policy_matched"}, nil
	case 1:
		return won[0] == OutcomeRerun, won[0], reasons, nil
	}
	return false, "", nil, fmt.Errorf("rerun policies are ambiguous: %s", strings.Join(won, ", "))
}

func init() { Register(func() (Engine, error) { return NewCedar() }) }
