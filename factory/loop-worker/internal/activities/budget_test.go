// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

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
