// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package engine

import (
	"context"
	"errors"

	"go.tbhb.dev/tbhbdev/factory/workflows/internal/policy"
)

// Engine is the Decide activity. The cedar-go v1.9.4 evaluation comes with the policy slice.
type Engine struct{}

var _ policy.Decider = Engine{}

// Decide is not implemented yet.
func (Engine) Decide(context.Context, policy.Request) (policy.Decision, error) {
	return policy.Decision{}, errors.New("engine: not implemented")
}
