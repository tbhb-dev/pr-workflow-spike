// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package classify sorts a failed CI job into a failure class from its log excerpt and annotations.
// Infrastructure classes are rerunnable; deterministic classes (and unknown) are never rerun.
package classify

import (
	"regexp"
	"strings"
)

// Class is a failure class.
type Class string

const (
	// Infrastructure: a rerun can pass.
	RunnerLost Class = "runner_lost"
	Network    Class = "network"
	CacheIO    Class = "cache_io"
	GitHub5xx  Class = "github_5xx"
	Timeout    Class = "timeout"

	// Deterministic: a rerun fails the same way.
	Compile        Class = "compile"
	Lint           Class = "lint"
	TestAssertion  Class = "test_assertion"
	GeneratedDrift Class = "generated_drift"
	SizeLimit      Class = "size_limit"

	// Unknown is treated as deterministic and recorded so the taxonomy grows.
	Unknown Class = "unknown"
)

// Rerunnable reports whether a rerun of a job in this class can help.
func (c Class) Rerunnable() bool {
	switch c {
	case RunnerLost, Network, CacheIO, GitHub5xx, Timeout:
		return true
	}
	return false
}

// Annotation is one check-run annotation of the failed job.
type Annotation struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Evidence is the line that decided the class, trimmed, and the rule that matched ("" for unknown).
type Evidence struct {
	Rule string `json:"rule"`
	Line string `json:"line"`
}

type rule struct {
	name  string
	class Class
	re    *regexp.Regexp
}

func r(name string, c Class, pat string) rule { return rule{name, c, regexp.MustCompile(pat)} }

// rules run in order and the first match wins. Runner loss goes first because it truncates the log, so
// whatever shows before the cut is not the cause. Deterministic rules come before the other
// infrastructure rules so a code failure that mentions a network word is never rerun. Timeout is last,
// so it only applies when no build or test failure matched above (a timeout with no test failure).
var rules = []rule{
	r("runner-lost", RunnerLost, `(?i)runner has received a shutdown signal|lost communication with the server|runner .*(?:lost|went offline)|no heartbeat`),

	r("go-compile", Compile, `(?m)^\S+\.go:\d+:\d+: .*(?:undefined|cannot use|declared and not used|imported and not used|missing return|syntax error)`),
	r("go-build-failed", Compile, `\[build failed\]`),
	r("tsc", Compile, `error TS\d+:`),
	r("rustc", Compile, `error\[E\d+\]`),
	r("c-compiler", Compile, `(?m)^\S+:\d+:\d+: (?:fatal )?error: `),
	r("python-syntax", Compile, `SyntaxError:|IndentationError:`),

	r("size-limit", SizeLimit, `(?i)size[- ]limit|exceeds (?:the )?(?:maximum|max|limit)|over (?:the )?budget|bundle size`),
	r("generated-drift", GeneratedDrift, `(?i)generated files? (?:are|is) (?:out of date|stale)|out of date, run|git diff --exit-code|modified by (?:the )?(?:build|generator)|please run .*(?:generate|gazelle)`),
	r("lint", Lint, `(?i)golangci-lint|eslint|ruff |flake8|shellcheck|would reformat|\((?:errcheck|staticcheck|govet|revive|gofmt)\)`),

	r("go-test-fail", TestAssertion, `(?m)^--- FAIL: |^FAIL\s+\S+|^\s+\S+_test\.go:\d+: `),
	r("assertion", TestAssertion, `AssertionError|\d+ (?:tests? )?failed|FAILED \(failures=`),
	r("bazel-test", TestAssertion, `(?m)^//\S+\s+.*FAILED`),

	r("github-5xx", GitHub5xx, `(?i)\b50[0234] (?:Service Unavailable|Bad Gateway|Internal Server Error|Gateway Time-?out)|(?:HTTP|status|error)[ :]*50[0234]\b`),
	r("cache-io", CacheIO, `(?i)failed to (?:restore|save) cache|cache service responded with|unable to reserve cache|failed to createcacheentry`),
	r("network", Network, `(?i)connection (?:reset|timed out|refused)|ECONNRESET|ETIMEDOUT|EAI_AGAIN|no such host|TLS handshake timeout|temporary failure in name resolution|could not resolve host|i/o timeout`),
	r("timeout", Timeout, `(?i)exceeded the maximum execution time|The job was canceled because|Command timed out|context deadline exceeded`),
}

// Classify returns the class of a failed job and the evidence for it. It is pure. Annotations are
// searched with the log, one line each as "path: message". jobName is not used by any rule yet; it is
// part of the signature so rules can key on it without changing callers.
func Classify(jobName, logExcerpt string, annotations []Annotation) (Class, Evidence) {
	text := logExcerpt
	for _, a := range annotations {
		text += "\n" + a.Path + ": " + a.Message
	}
	for _, ru := range rules {
		if loc := ru.re.FindStringIndex(text); loc != nil {
			return ru.class, Evidence{Rule: ru.name, Line: lineAt(text, loc[0])}
		}
	}
	return Unknown, Evidence{}
}

// lineAt is the trimmed line containing offset i, cut to 300 bytes.
func lineAt(s string, i int) string {
	start := strings.LastIndexByte(s[:i], '\n') + 1
	end := len(s)
	if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
		end = i + n
	}
	l := strings.TrimSpace(s[start:end])
	if len(l) > 300 {
		l = l[:300]
	}
	return l
}
