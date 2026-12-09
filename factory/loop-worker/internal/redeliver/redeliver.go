// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package redeliver retries failed webhook deliveries. GitHub never does, so on a schedule the edge lists
// the App's recent deliveries and redelivers each failed one once per GUID.
package redeliver

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
)

// GitHub is the App-authenticated part of the GitHub API the loop needs.
type GitHub interface {
	ListHookDeliveries(ctx context.Context) ([]ghclient.HookDelivery, error)
	RedeliverHook(ctx context.Context, id int64) error
}

// Record is one redelivery attempt, as the UI shows it.
type Record struct {
	At         time.Time
	ID         int64
	GUID       string
	Event      string
	StatusCode int // the failed delivery's status code
	Err        string
}

const keep = 100

// Redeliverer holds the log and the set of GUIDs already redelivered.
type Redeliverer struct {
	GH  GitHub
	Log *slog.Logger
	Now func() time.Time // default time.Now

	mu    sync.Mutex
	done  map[string]bool
	recs  []Record // newest first
	count int
}

// Count is the number of redeliveries accepted by GitHub since start.
func (r *Redeliverer) Count() int { r.mu.Lock(); defer r.mu.Unlock(); return r.count }

// Records returns up to n attempts, newest first.
func (r *Redeliverer) Records(n int) []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Record(nil), r.recs[:min(n, len(r.recs))]...)
}

// Once is one pass: redeliver each failed delivery whose GUID has not already been redelivered
// successfully (by us, or as a successful delivery in the list).
func (r *Redeliverer) Once(ctx context.Context) error {
	ds, err := r.GH.ListHookDeliveries(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.done == nil {
		r.done = map[string]bool{}
	}
	for _, d := range ds {
		if !d.Failed() {
			r.done[d.GUID] = true // delivered fine, first time or on a redelivery
		}
	}
	r.mu.Unlock()
	for _, d := range ds {
		r.mu.Lock()
		skip := r.done[d.GUID]
		r.mu.Unlock()
		if !d.Failed() || skip {
			continue
		}
		err := r.GH.RedeliverHook(ctx, d.ID)
		rec := Record{ID: d.ID, GUID: d.GUID, Event: d.Event, StatusCode: d.StatusCode}
		if r.Now != nil {
			rec.At = r.Now()
		} else {
			rec.At = time.Now()
		}
		r.mu.Lock()
		if err != nil {
			rec.Err = err.Error()
		} else {
			r.done[d.GUID] = true
			r.count++
		}
		r.recs = append([]Record{rec}, r.recs...)
		if len(r.recs) > keep {
			r.recs = r.recs[:keep]
		}
		r.mu.Unlock()
		if r.Log != nil {
			r.Log.Info("redelivered webhook", "delivery", d.ID, "guid", d.GUID, "event", d.Event, "status_code", d.StatusCode, "err", rec.Err)
		}
	}
	return nil
}

// Run calls Once every interval until ctx ends. A failed pass is logged and tried again next time.
func (r *Redeliverer) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := r.Once(ctx); err != nil && ctx.Err() == nil && r.Log != nil {
			r.Log.Warn("webhook redelivery pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
