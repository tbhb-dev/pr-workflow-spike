// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestHookDeliveriesUseAppJWT(t *testing.T) {
	_, keyFile := genKey(t)
	var auths []string
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		if r.Method == "GET" {
			w.Write([]byte(`[{"id":9,"guid":"g","status":"Invalid HTTP Response: 502","status_code":502,"event":"push"}]`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}, func(o *Options) { o.StaticToken, o.AppID, o.KeyFile, o.Repo = "", "42", keyFile, "o/r" })
	ds, err := f.c.ListHookDeliveries(context.Background())
	if err != nil || len(ds) != 1 || ds[0].ID != 9 || !ds[0].Failed() {
		t.Fatalf("ds=%v err=%v", ds, err)
	}
	if err := f.c.RedeliverHook(context.Background(), 9); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.hits, ","); got != "GET /app/hook/deliveries?per_page=100,POST /app/hook/deliveries/9/attempts" {
		t.Fatalf("hits %s", got)
	}
	for _, a := range auths {
		if strings.Count(a, ".") != 2 { // Bearer <jwt>: header.claims.signature
			t.Fatalf("not a JWT: %q", a)
		}
	}
}
