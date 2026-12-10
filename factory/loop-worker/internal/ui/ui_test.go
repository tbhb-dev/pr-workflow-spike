// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/model"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/redeliver"
)

type fakeVis struct{ queries []string }

func (f *fakeVis) List(_ context.Context, q string) ([]WorkflowRow, error) {
	f.queries = append(f.queries, q)
	switch {
	case q == "WorkflowId STARTS_WITH 'pr/'":
		return []WorkflowRow{{ID: "pr/o/r/7", Type: "PR", Status: "Running", Stage: "review", PR: "7", Repo: "o/r", Loop: "pr", StartTime: time.Unix(0, 0)}}, nil
	case strings.HasPrefix(q, "ParentWorkflowId = 'pr/o/r/7'"):
		return []WorkflowRow{{ID: "pr/o/r/7/review-1", Type: "Review", Status: "Completed", ParentID: "pr/o/r/7"}}, nil
	case q == "WorkflowId STARTS_WITH 'repo/'":
		return []WorkflowRow{{ID: "repo/o/r", Type: "Router", Status: "Running"}}, nil
	case q == "WorkflowId STARTS_WITH 'cap/'":
		return []WorkflowRow{{ID: "cap/global", Type: "Cap", Status: "Running"}}, nil
	}
	return nil, nil
}

func testDeps() Deps {
	return Deps{
		Visibility: &fakeVis{},
		Deliveries: func(int) []model.Delivery {
			return []model.Delivery{{ID: "d-1", Event: "pull_request", Note: "<script>alert(1)</script>"}}
		},
		Redeliveries: func(int) []redeliver.Record {
			return []redeliver.Record{{ID: 77, GUID: "guid-x", Event: "push", StatusCode: 502}}
		},
		RedeliveryCount: func() int { return 1 },
		Events: func(int) []model.EventRecord {
			return []model.EventRecord{{Subject: "gh.pr.7", Seq: 42, DeliveryID: "d-1", Instance: "edge", NumDeliver: 2, Ack: "acked", Action: "signal x"}}
		},
		Workers: func(context.Context) []model.WorkerStatus {
			return []model.WorkerStatus{
				{Instance: "edge", Admitting: true, Leases: 1, MaxRuns: 2},
				{Instance: "worker", Admitting: false, DenyReason: "pressure too high"},
			}
		},
		Stream: func(context.Context) (StreamSummary, error) {
			return StreamSummary{Messages: 9, Consumers: 1, AckPending: 3, Redelivered: 4, Consumer: "loop"}, nil
		},
	}
}

func TestPages(t *testing.T) {
	h := New(testDeps())
	tests := []struct {
		path string
		want []string
	}{
		{"/", []string{"pr/o/r/7", "pr/o/r/7/review-1", "repo/o/r", "cap/global", "review", `content="5"`}},
		{"/deliveries", []string{"d-1", "pull_request", "Redeliveries (1)", "guid-x", "502"}},
		{"/events", []string{"gh.pr.7", "42", "9 messages", "3 ack pending", "4 redelivered", "acked"}},
		{"/workers", []string{"pressure too high", `class="ok"`, `class="bad"`, "1/2"}},
		{"/healthz", []string{"ok"}},
		{"/style.css", []string{"font"}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != 200 {
				t.Fatalf("status %d", rec.Code)
			}
			if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
				t.Errorf("missing security headers: %v", rec.Header())
			}
			for _, w := range tt.want {
				if !strings.Contains(rec.Body.String(), w) {
					t.Errorf("body lacks %q:\n%s", w, rec.Body)
				}
			}
		})
	}
}

func TestNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	New(testDeps()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != 404 {
		t.Errorf("status %d", rec.Code)
	}
}

func TestMethods(t *testing.T) {
	h := New(testDeps())
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(m, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d", m, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/healthz", nil))
	if rec.Code != 200 {
		t.Errorf("HEAD: status %d", rec.Code)
	}
}

func TestEscaping(t *testing.T) {
	rec := httptest.NewRecorder()
	New(testDeps()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/deliveries", nil))
	body := rec.Body.String()
	if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("not escaped:\n%s", body)
	}
}

type errVis struct{}

func (errVis) List(context.Context, string) ([]WorkflowRow, error) { return nil, errors.New("boom") }

func TestIndexVisibilityError(t *testing.T) {
	d := testDeps()
	d.Visibility = errVis{}
	rec := httptest.NewRecorder()
	New(d).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestQuote(t *testing.T) {
	if got := quote(`a'b\c`); got != `a\'b\\c` {
		t.Errorf("got %q", got)
	}
}

func TestListenLocalRefusals(t *testing.T) {
	tests := []struct {
		addr, container string
		refuse          bool
	}{
		{":8090", "", true},
		{"0.0.0.0:8090", "", true},
		{"0.0.0.0:8090", "0", true},
		{"192.0.2.1:8090", "1", true},
		{"example.invalid:8090", "", true},
		{"8090", "", true},
		{"[::]:8090", "1", true},
	}
	for _, tt := range tests {
		t.Run(tt.addr+"/"+tt.container, func(t *testing.T) {
			t.Setenv("SPIKE_UI_IN_CONTAINER", tt.container)
			err := ListenLocal(context.Background(), tt.addr, http.NotFoundHandler())
			if err == nil {
				t.Fatal("expected refusal")
			}
		})
	}
}

func TestListenLocalAccepts(t *testing.T) {
	t.Setenv("SPIKE_UI_IN_CONTAINER", "")
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0", "localhost:0"} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- ListenLocal(ctx, addr, http.NotFoundHandler()) }()
		time.Sleep(50 * time.Millisecond)
		cancel()
		if err := <-done; err != nil && !strings.Contains(err.Error(), "address family") && !strings.Contains(err.Error(), "cannot assign") {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestPRLinks(t *testing.T) {
	rec := httptest.NewRecorder()
	New(testDeps()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if want := `<a href="https://github.com/o/r/pull/7">o/r#7</a>`; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("list row lacks %q", want)
	}
	for _, tt := range []struct{ repo, n, want string }{
		{"o/r", "7", "https://github.com/o/r/pull/7"},
		{"", "7", ""},
		{"o/r", "", ""},
		{"o/r", "7/../x", ""},
		{"o", "7", ""},
		{"o/r\"><b>", "7", ""},
	} {
		if got := prURL(tt.repo, tt.n); got != tt.want {
			t.Errorf("prURL(%q, %q) = %q, want %q", tt.repo, tt.n, got, tt.want)
		}
	}
}
