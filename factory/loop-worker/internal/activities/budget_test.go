// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func TestBudgetErrorIsRetryableWithBackoff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		want  time.Duration
	}{
		{"short wait is raised", time.Second, minBudgetWait},
		{"reported wait is kept", 2 * time.Minute, 2 * time.Minute},
		{"long wait is capped", 40 * time.Minute, maxBudgetWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fmt.Errorf("read: %w", &ghclient.BudgetError{Reason: "r", RetryAfter: tc.after})
			var ae *temporal.ApplicationError
			if !errors.As(budgetError(in), &ae) || ae.Type() != wf.ErrBudget || ae.NonRetryable() || ae.NextRetryDelay() != tc.want {
				t.Fatalf("got %+v, want retryable %s after %v", ae, wf.ErrBudget, tc.want)
			}
		})
	}
	other := errors.New("boom")
	if budgetError(other) != other || budgetError(nil) != nil {
		t.Fatal("other errors pass through")
	}
}

type recLogger struct{ lines *[]string }

func (r recLogger) add(msg string, kv []any) {
	*r.lines = append(*r.lines, fmt.Sprintln(append([]any{msg}, kv...)...))
}
func (r recLogger) Debug(msg string, kv ...any) { r.add(msg, kv) }
func (r recLogger) Info(msg string, kv ...any)  { r.add(msg, kv) }
func (r recLogger) Warn(msg string, kv ...any)  { r.add(msg, kv) }
func (r recLogger) Error(msg string, kv ...any) { r.add(msg, kv) }

// The interceptor logs the requests an activity sent under its name, and turns a budget refusal into the retryable error.
func TestInterceptorCountsAndMapsBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }))
	defer srv.Close()
	gh, err := ghclient.New(ghclient.Options{BaseURL: srv.URL, StaticToken: "t", Ceiling: 3})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	var s testsuite.WorkflowTestSuite
	s.SetLogger(recLogger{&lines})
	env := s.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{&GitHubInterceptor{}}})
	var runs int
	two := func(ctx context.Context) error {
		runs++
		for _, p := range []string{"/a", "/b"} { // a new path per run: an identical GET is memoised and sends nothing
			if _, err := gh.REST(ctx, "GET", fmt.Sprintf("%s%d", p, runs), nil); err != nil {
				return err
			}
		}
		return nil
	}
	env.RegisterActivityWithOptions(two, activity.RegisterOptions{Name: "Two"})
	if _, err := env.ExecuteActivity("Two"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lines, "\n"); !strings.Contains(got, "github requests") || !strings.Contains(got, "activity Two") || !strings.Contains(got, "requests 2") {
		t.Fatalf("log lines: %q", got)
	}
	// One request left in the budget: the third of the next activity is refused.
	_, err = env.ExecuteActivity("Two")
	var ae *temporal.ApplicationError
	if !errors.As(err, &ae) || ae.Type() != wf.ErrBudget || ae.NonRetryable() {
		t.Fatalf("err = %v, want a retryable %s", err, wf.ErrBudget)
	}
}
