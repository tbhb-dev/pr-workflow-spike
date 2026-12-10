// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"sync/atomic"
)

// Count is the number of requests sent under one context, so a caller (an activity) can log what it spent.
type Count struct{ n atomic.Int64 }

// N is the number of requests counted so far.
func (c *Count) N() int { return int(c.n.Load()) }

type countKey struct{}

// WithCount returns a context in which every request any Client sends is also added to the returned Count.
func WithCount(ctx context.Context) (context.Context, *Count) {
	c := &Count{}
	return context.WithValue(ctx, countKey{}, c), c
}

func countOf(ctx context.Context) {
	if c, ok := ctx.Value(countKey{}).(*Count); ok {
		c.n.Add(1)
	}
}
