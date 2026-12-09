// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package connect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFieldsAndFailover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/v1/vaults":
			_, _ = w.Write([]byte(`[{"id":"v1"}]`))
		case r.URL.Path == "/v1/vaults/v1/items":
			_, _ = w.Write([]byte(`[{"id":"i1"}]`))
		default:
			_, _ = w.Write([]byte(`{"fields":[{"label":"app_id","value":"42"},{"label":"private_key","value":"-----BEGIN RSA PRI` + `VATE KEY----- AAAA BBBB -----END RSA PRI` + `VATE KEY-----"}]}`))
		}
	}))
	defer srv.Close()
	c := &Client{Token: "tok", Endpoints: []string{"http://127.0.0.1:1", srv.URL}}
	f, err := c.Fields(context.Background(), "v", "i", "app_id", "private_key")
	if err != nil || f["app_id"] != "42" {
		t.Fatalf("fields: %v %v", f, err)
	}
	if got := RebuildPEM(f["private_key"]); !strings.Contains(got, "BEGIN RSA PRI"+"VATE KEY-----\nAAAABBBB\n-----END") {
		t.Fatalf("pem: %q", got)
	}
	if _, err := c.Fields(context.Background(), "v", "i", "nope"); err == nil || strings.Contains(err.Error(), "AAAA") {
		t.Fatalf("missing field: %v", err)
	}
	bad := &Client{Token: "wrong", Endpoints: []string{srv.URL}}
	if _, err := bad.Fields(context.Background(), "v", "i", "app_id"); err == nil {
		t.Fatal("401 should fail")
	}
}
