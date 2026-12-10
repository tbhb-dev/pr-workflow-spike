// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"errors"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

const (
	minBudgetWait = 15 * time.Second
	maxBudgetWait = 5 * time.Minute
)

// budgetError turns a ghclient.BudgetError into a retryable application error with the client's wait as the
// next retry delay (bounded); any other error is returned unchanged.
func budgetError(err error) error {
	var be *ghclient.BudgetError
	if !errors.As(err, &be) {
		return err
	}
	d := min(max(be.RetryAfter, minBudgetWait), maxBudgetWait)
	return temporal.NewApplicationErrorWithOptions(err.Error(), wf.ErrBudget, temporal.ApplicationErrorOptions{NextRetryDelay: d, Cause: err})
}

// GitHubInterceptor wraps every activity of a worker: it counts the GitHub requests the activity sends (all
// clients) and logs the count with the activity name, and it maps a budget refusal to the retryable error.
type GitHubInterceptor struct{ interceptor.InterceptorBase }

func (GitHubInterceptor) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	return &ghActivity{ActivityInboundInterceptorBase: interceptor.ActivityInboundInterceptorBase{Next: next}}
}

type ghActivity struct {
	interceptor.ActivityInboundInterceptorBase
}

func (g *ghActivity) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	ctx, n := ghclient.WithCount(ctx)
	out, err := g.Next.ExecuteActivity(ctx, in)
	if c := n.N(); c > 0 {
		info := activity.GetInfo(ctx)
		activity.GetLogger(ctx).Info("github requests", "activity", info.ActivityType.Name, "requests", c, "attempt", info.Attempt, "failed", err != nil)
	}
	return out, budgetError(err)
}
