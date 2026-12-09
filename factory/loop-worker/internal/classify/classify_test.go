// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package classify

import "testing"

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		log  string
		ann  []Annotation
		want Class
	}{
		{"runner shutdown", "step 3\nThe runner has received a shutdown signal. This can happen when the runner service is stopped.", nil, RunnerLost},
		{"runner lost comms", "##[error]The hosted runner lost communication with the server.", nil, RunnerLost},
		{"dial reset", "go: downloading x\nread tcp 10.0.0.1:443: connection reset by peer", nil, Network},
		{"dns", "curl: (6) Could not resolve host: proxy.golang.org", nil, Network},
		{"cache restore", "Warning: Failed to restore cache: Cache service responded with 400", nil, CacheIO},
		{"cache reserve", "Unable to reserve cache with key go-abc, another job may be creating this cache.", nil, CacheIO},
		{"github 502", "fatal: unable to access 'https://github.com/o/r/': The requested URL returned error: 502 Bad Gateway", nil, GitHub5xx},
		{"github 503 annotation", "step failed", []Annotation{{".github", "HTTP 503 Service Unavailable"}}, GitHub5xx},
		{"timeout", "Build started\n##[error]The job was canceled because it exceeded the maximum execution time of 30 minutes.", nil, Timeout},
		{"timeout command", "Command timed out after 600s", nil, Timeout},
		{"go compile", "# example/pkg\npkg/a.go:12:5: undefined: foo\nFAIL\texample/pkg [build failed]", nil, Compile},
		{"tsc", "src/a.ts(3,1): error TS2304: Cannot find name 'x'.", nil, Compile},
		{"lint golangci", "pkg/a.go:9:2: Error return value is not checked (errcheck)\nlevel=error msg=\"golangci-lint run failed\"", nil, Lint},
		{"lint shellcheck", "In deploy.sh line 4:\nshellcheck: SC2086", nil, Lint},
		{"go test", "=== RUN   TestX\n    x_test.go:20: got 1, want 2\n--- FAIL: TestX (0.00s)\nFAIL\texample/pkg\t0.01s", nil, TestAssertion},
		{"pytest", "E   AssertionError: assert 1 == 2\n1 failed, 3 passed in 0.12s", nil, TestAssertion},
		{"drift", "Error: generated files are out of date, run `bazel run //:gazelle`", nil, GeneratedDrift},
		{"drift diff", "+ git diff --exit-code\ndiff --git a/go.sum b/go.sum", nil, GeneratedDrift},
		{"size", "dist/app.js exceeds the maximum size of 500 KB", nil, SizeLimit},
		{"size limit", "size-limit: Total size is over the budget", nil, SizeLimit},
		{"test failure beats timeout", "--- FAIL: TestSlow (30.00s)\n    x_test.go:5: context deadline exceeded", nil, TestAssertion},
		{"unknown", "step 1\nsomething odd happened\nexit code 3", nil, Unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ev := Classify("job", c.log, c.ann)
			if got != c.want {
				t.Fatalf("class = %s (%+v), want %s", got, ev, c.want)
			}
			if (got == Unknown) != (ev.Line == "") {
				t.Fatalf("evidence %+v does not match class %s", ev, got)
			}
		})
	}
}

func TestRerunnable(t *testing.T) {
	for _, c := range []Class{RunnerLost, Network, CacheIO, GitHub5xx, Timeout} {
		if !c.Rerunnable() {
			t.Errorf("%s should be rerunnable", c)
		}
	}
	for _, c := range []Class{Compile, Lint, TestAssertion, GeneratedDrift, SizeLimit, Unknown} {
		if c.Rerunnable() {
			t.Errorf("%s must not be rerunnable", c)
		}
	}
}
