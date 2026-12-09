// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package redeliver

import (
	"context"
	"testing"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
)

type fakeGH struct {
	list []ghclient.HookDelivery
	sent []int64
}

func (f *fakeGH) ListHookDeliveries(context.Context) ([]ghclient.HookDelivery, error) {
	return f.list, nil
}

func (f *fakeGH) RedeliverHook(_ context.Context, id int64) error {
	f.sent = append(f.sent, id)
	return nil
}

func TestRedeliversFailedOnce(t *testing.T) {
	gh := &fakeGH{list: []ghclient.HookDelivery{
		{ID: 1, GUID: "ok", StatusCode: 200},
		{ID: 2, GUID: "bad", StatusCode: 502},
		{ID: 3, GUID: "fixed", StatusCode: 500},
		{ID: 4, GUID: "fixed", StatusCode: 200, Redelivery: true},
	}}
	r := &Redeliverer{GH: gh}
	for range 3 { // later passes still list the same failed delivery
		if err := r.Once(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(gh.sent) != 1 || gh.sent[0] != 2 {
		t.Fatalf("redelivered %v, want only [2]", gh.sent)
	}
	if r.Count() != 1 || len(r.Records(10)) != 1 || r.Records(10)[0].GUID != "bad" {
		t.Fatalf("count=%d records=%v", r.Count(), r.Records(10))
	}
}
