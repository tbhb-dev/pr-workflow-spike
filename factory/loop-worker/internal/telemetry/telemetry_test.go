// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package telemetry

import "testing"

func TestLocalEndpoint(t *testing.T) {
	for ep, want := range map[string]bool{
		"http://127.0.0.1:4318":          true,
		"http://localhost:4318":          true,
		"http://otelcol:4318":            true,
		"http://localhost.example.com":   false,
		"http://x.example/?127.0.0.1":    false,
		"https://evil.example/localhost": false,
		"://bad":                         false,
	} {
		if got := localEndpoint(ep); got != want {
			t.Errorf("localEndpoint(%q) = %v, want %v", ep, got, want)
		}
	}
}

func TestParseWorkflowID(t *testing.T) {
	for _, c := range []struct {
		id        string
		repo      string
		issue, pr int
	}{
		{"pr/o/r/7", "o/r", 0, 7},
		{"build/o/r/12/1", "o/r", 12, 0},
		{"intake/o/r/12/1", "o/r", 12, 0},
		{"intake/o/r/12", "o/r", 12, 0},
		{"run/o/r/issue-5/k", "o/r", 5, 0},
		{"run/o/r/9/k", "o/r", 0, 9},
		{"other/o/r", "o/r", 0, 0},
	} {
		k := ParseWorkflowID(c.id)
		if k.Repo != c.repo || k.Issue != c.issue || k.PR != c.pr {
			t.Errorf("%s: got %+v", c.id, k)
		}
	}
}
