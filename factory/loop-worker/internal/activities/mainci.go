// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"errors"
	"net/url"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// failedJob reports whether a job ended red.
func failedJob(j ghclient.Job) bool {
	return j.Status == "completed" && (j.Conclusion == "failure" || j.Conclusion == "timed_out")
}

// ReadMainCI reads main's CI at a merged PR's merge commit. For each failed job it also reports whether the
// same job was red on the commit before the merge and whether the job has flaked on main (failed in one
// attempt of a run that later passed). It issues no reruns.
func (a *A) ReadMainCI(ctx context.Context, repo string, n int) (wf.MainState, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "main.step", trace.WithAttributes(telemetry.Keys{Repo: repo, PR: n}.Attrs()...))
	defer span.End()
	a.GH.Fresh()
	p, err := a.GH.GetPR(ctx, repo, n)
	if err != nil {
		return wf.MainState{}, err
	}
	if p.MergeSHA == "" {
		return wf.MainState{}, errors.New("pull request has no merge commit")
	}
	ms := wf.MainState{SHA: p.MergeSHA, CI: "none"}
	runs, err := a.GH.ListRuns(ctx, repo, "head_sha="+ms.SHA)
	if err != nil {
		return ms, err
	}
	var failed []ghclient.WorkflowRun
	for _, r := range runs {
		switch {
		case r.Status != "completed":
			ms.CI = "pending"
		case r.Conclusion == "success" || r.Conclusion == "skipped" || r.Conclusion == "neutral":
			if ms.CI == "none" {
				ms.CI = "success"
			}
		default:
			failed = append(failed, r)
		}
	}
	if ms.CI == "pending" || len(failed) == 0 {
		return ms, nil
	}
	ms.CI = "failure"
	if ms.Prev, err = a.GH.CommitParent(ctx, repo, ms.SHA); err != nil {
		return ms, err
	}
	prevRed, err := a.redJobs(ctx, repo, "head_sha="+ms.Prev)
	if err != nil {
		return ms, err
	}
	flaky, err := a.flakyJobs(ctx, repo, p.BaseRef)
	if err != nil {
		return ms, err
	}
	for _, r := range failed {
		cls, err := a.ClassifyFailedJobs(ctx, repo, r.ID)
		if err != nil {
			return ms, err
		}
		for _, c := range cls {
			ms.Jobs = append(ms.Jobs, wf.MainJob{JobClass: c, RunID: r.ID, PrevRed: prevRed[c.Job], Flaky: flaky[c.Job]})
		}
	}
	return ms, nil
}

// redJobs is the set of job names that failed in the failed runs matching query.
func (a *A) redJobs(ctx context.Context, repo, query string) (map[string]bool, error) {
	out := map[string]bool{}
	runs, err := a.GH.ListRuns(ctx, repo, query)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.Status != "completed" || r.Conclusion == "success" {
			continue
		}
		jobs, err := a.GH.RunJobs(ctx, repo, r.ID)
		if err != nil {
			return nil, err
		}
		for _, j := range jobs {
			if failedJob(j) {
				out[j.Name] = true
			}
		}
	}
	return out, nil
}

// flakyWindow bounds how far back flakyJobs looks, so the cost does not grow with the repo's history.
const flakyWindow = 14 * 24 * time.Hour

// flakyJobs is the set of job names that failed in an earlier attempt of a run on the base branch that
// then passed, within flakyWindow.
func (a *A) flakyJobs(ctx context.Context, repo, base string) (map[string]bool, error) {
	out := map[string]bool{}
	since := time.Now().Add(-flakyWindow).UTC().Format("2006-01-02")
	runs, err := a.GH.ListRuns(ctx, repo, "branch="+url.QueryEscape(base)+"&status=success&created=>="+since)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.RunAttempt < 2 {
			continue
		}
		for at := 1; at < r.RunAttempt; at++ {
			jobs, err := a.GH.RunAttemptJobs(ctx, repo, r.ID, at)
			if err != nil {
				return nil, err
			}
			for _, j := range jobs {
				if failedJob(j) {
					out[j.Name] = true
				}
			}
		}
	}
	return out, nil
}

// RerunCI re-runs the failed jobs of a workflow run through the GitHub client.
func (a *A) RerunCI(ctx context.Context, repo string, runID int64) error {
	return a.GH.RerunFailedJobs(ctx, repo, runID)
}
