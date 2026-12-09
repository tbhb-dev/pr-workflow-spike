// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"strings"
	"testing"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

type fakeTC struct {
	client.Client
	err error
}

func (f fakeTC) SignalWorkflow(context.Context, string, string, string, interface{}) error {
	return f.err
}

func TestSignalPR(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantErr bool
	}{
		{"success", nil, false},
		{"not found", serviceerror.NewNotFound("workflow not found for ID"), false},
		{"already completed", serviceerror.NewNotFound("workflow execution already completed"), false},
		{"unavailable", serviceerror.NewUnavailable("down"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &A{TC: fakeTC{err: c.err}}
			n, err := a.SignalPR(context.Background(), wf.Event{Repo: "o/r", PR: 7})
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if !c.wantErr && n != 1 {
				t.Fatalf("n = %d, want 1", n)
			}
		})
	}
}

func TestClosedIssue(t *testing.T) {
	for body, want := range map[string]int{"Refs #34": 34, "refs #5 and more": 5, "Closes #7": 0, "no link": 0, "": 0} {
		if got := closedIssue(body); got != want {
			t.Errorf("closedIssue(%q) = %d, want %d", body, got, want)
		}
	}
}

func TestLatestReviewBody(t *testing.T) {
	long := strings.Repeat("x", maxReviewBrief+10)
	revs := []ghclient.Review{
		{State: "CHANGES_REQUESTED", CommitID: "h1", Body: "old"},
		{State: "CHANGES_REQUESTED", CommitID: "h1", Body: long},
		{State: "CHANGES_REQUESTED", CommitID: "h0", Body: "other head"},
		{State: "COMMENT", CommitID: "h1", Body: "chatter"},
	}
	if got := latestReviewBody(revs, "h1"); len(got) != maxReviewBrief {
		t.Fatalf("len=%d", len(got))
	}
	if got := latestReviewBody(revs, "h2"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestReconcileReviewReadsTheHead(t *testing.T) {
	revs := []ghclient.Review{
		{ID: 1, State: "CHANGES_REQUESTED", CommitID: "h1", Body: "old"},
		{ID: 2, State: "COMMENTED", CommitID: "h2"},
		{ID: 3, State: "APPROVED", CommitID: "h2", Body: "ok"},
	}
	if got := reconcileReview(revs, "h2"); !got.Found || got.ReviewID != 3 || got.Verdict != wf.VerdictApprove {
		t.Fatalf("h2: %+v", got)
	}
	if got := reconcileReview(revs, "h1"); !got.Found || got.Verdict != wf.VerdictRequestChanges {
		t.Fatalf("h1: %+v", got)
	}
	if got := reconcileReview(revs, "h3"); got.Found || got.Seen == "" {
		t.Fatalf("h3: %+v", got)
	}
}
