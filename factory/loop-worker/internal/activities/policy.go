// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/classify"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/policy"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/triage"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// decide asks the policy. No policy loaded is an error, so every caller fails closed.
func (a *A) decide(ctx context.Context, k policy.Kind, in map[string]any) (policy.Decision, error) {
	if a.Policy == nil {
		return policy.Decision{}, fmt.Errorf("no policy loaded for %s", k)
	}
	return a.Policy.Decide(ctx, k, in)
}

// tierInput is the tier policy's input for a PR's changed files and labels. A rename counts both paths, so
// moving a file out of policy/ is still a policy change.
func tierInput(files []ghclient.File, labels []string) map[string]any {
	paths, adds, dels := []any{}, 0, 0
	for _, f := range files {
		paths = append(paths, f.Path)
		if f.PreviousPath != "" {
			paths = append(paths, f.PreviousPath)
		}
		adds, dels = adds+f.Additions, dels+f.Deletions
	}
	ls := make([]any, len(labels))
	for i, l := range labels {
		ls[i] = l
	}
	return map[string]any{"paths": paths, "additions": adds, "deletions": dels, "labels": ls}
}

// DecideTier reads the PR's changed files, size and labels and asks the tier policy. The head must still be
// the one the caller saw. An error means model review: the workflow never skips a review on a failed decision.
func (a *A) DecideTier(ctx context.Context, repo string, n int, head string) (wf.TierDecision, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "policy.tier", trace.WithAttributes(telemetry.Keys{Repo: repo, PR: n, Head: head}.Attrs()...))
	defer span.End()
	a.GH.Fresh()
	p, err := a.GH.GetPR(ctx, repo, n)
	if err != nil {
		return wf.TierDecision{}, err
	}
	if p.HeadSHA != head {
		return wf.TierDecision{}, nonRetryable("head_moved", "head is "+p.HeadSHA+", not "+head)
	}
	files, err := a.GH.PRFiles(ctx, repo, n)
	if err != nil {
		return wf.TierDecision{}, err
	}
	d, err := a.decide(ctx, policy.KindTier, tierInput(files, p.Labels))
	if err != nil {
		return wf.TierDecision{}, nonRetryable("policy_error", err.Error())
	}
	return wf.TierDecision{Outcome: d.Outcome, Policy: strings.Join(d.Reasons, ",")}, nil
}

// ApproveTier0 approves the PR at the head as the auto-reviews App, for a PR the tier policy put at tier 0.
func (a *A) ApproveTier0(ctx context.Context, repo string, n int, head, policyID string) error {
	if a.Auto == nil {
		return nonRetryable("no_auto_app", "no auto-reviews App is configured")
	}
	_, err := a.Auto.REST(ctx, "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, n),
		map[string]any{"commit_id": head, "event": "APPROVE", "body": "tier 0: approved by policy " + policyID})
	return err
}

// DecideMerge asks the merge policy before MergePR. An engine error is a deny.
func (a *A) DecideMerge(ctx context.Context, q wf.MergeQuery) (wf.PolicyResult, error) {
	d, err := a.decide(ctx, policy.KindMerge, map[string]any{
		"head_sha": q.Head, "ci_conclusion": q.CIConclusion, "ci_head_sha": q.CIHead,
		"maker_run_id": q.MakerRunID, "maker_model": q.MakerModel,
		"review_verdict": q.ReviewVerdict, "review_head_sha": q.ReviewHead, "review_run_id": q.ReviewRunID, "review_model": q.ReviewModel,
		"tier0": q.Tier0, "app_approved_head_sha": q.AppApprovedHead,
	})
	if err != nil {
		return wf.PolicyResult{Outcome: policy.OutcomeDeny, Reason: "policy error: " + err.Error()}, nil
	}
	return wf.PolicyResult{Allow: d.Allow, Outcome: d.Outcome, Reason: strings.Join(d.Reasons, ",")}, nil
}

// DecideRerun asks the rerun policy about each failed job, in order. A rule-classified job has source "rule" and
// confidence 1. An engine error is an incident for that job, which never reruns.
func (a *A) DecideRerun(ctx context.Context, qs []wf.RerunQuery) ([]wf.PolicyResult, error) {
	out := make([]wf.PolicyResult, len(qs))
	for i, q := range qs {
		in := triage.Result{Class: triage.RerunClassOf(classify.Class(q.Class)), Source: triage.SourceRule, Confidence: 1}.
			RerunInput(q.OnMain, q.PriorAttempts, q.MainSameClass)
		d, err := a.decide(ctx, policy.KindRerun, in)
		if err != nil {
			out[i] = wf.PolicyResult{Outcome: policy.OutcomeIncident, Reason: "policy error: " + err.Error()}
			continue
		}
		out[i] = wf.PolicyResult{Allow: d.Allow, Outcome: d.Outcome, Reason: strings.Join(d.Reasons, ",")}
	}
	return out, nil
}
