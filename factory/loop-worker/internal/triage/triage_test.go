// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package triage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMechanical(t *testing.T) {
	wf := func(et, at, msg string) Failure {
		return Failure{Kind: "workflow", ErrType: et, AppType: at, Message: msg}
	}
	ci := func(log string) Failure { return Failure{Kind: "ci", Job: "build", Log: log} }
	cases := []struct {
		name string
		f    Failure
		want Class
		rule string
	}{
		{"completed", wf("ApplicationError", "", "workflow execution already completed"), FlakeInfra, "already-completed"},
		{"lease", wf("ApplicationError", "lease_expired", "claim gone"), FlakeInfra, "lease-expired"},
		{"fix limit", wf("ApplicationError", "", "fix limit reached (6)"), Loop, "fix-limit"},
		{"s2s", wf("TimeoutError", "", "activity ScheduleToStart timeout"), FlakeInfra, "schedule-to-start"},
		{"s2s snake", wf("TimeoutError", "", "TIMEOUT_TYPE_SCHEDULE_TO_START"), FlakeInfra, "schedule-to-start"},
		{"refused", wf("ApplicationError", "", "launch refused by host admission: no free slot"), FlakeInfra, "launcher-refused"},
		{"rate", wf("ApplicationError", "", "github: API rate limit exceeded"), FlakeInfra, "rate-limit"},
		{"gh deadline", wf("ApplicationError", "", "Get api.github.com/repos: context deadline exceeded"), FlakeInfra, "github-deadline"},
		{"panic", wf("PanicError", "", "runtime error: invalid memory address or nil pointer dereference"), Defect, "nil-panic"},
		{"panic text", wf("PanicError", "", "panic: nil pointer dereference in activities.go"), Defect, "nil-panic"},
		{"conflict", wf("ApplicationError", "", "merge conflict in internal/x.go"), BaseDrift, "merge-conflict"},
		{"behind", wf("ApplicationError", "", "branch is behind main"), BaseDrift, "merge-conflict"},
		{"check missing", wf("ApplicationError", "", "required check lint never reported"), CheckGap, "check-missing"},
		{"ci runner", ci("The runner has received a shutdown signal"), FlakeInfra, "runner-lost"},
		{"ci network", ci("dial tcp: i/o timeout"), FlakeInfra, "network"},
		{"ci cache", ci("Failed to restore cache entry"), FlakeInfra, "cache-io"},
		{"ci compile", ci("main.go:3:2: undefined: foo"), Defect, "go-compile"},
		{"ci test", ci("--- FAIL: TestX (0.00s)"), Defect, "go-test-fail"},
		{"ci lint", ci("golangci-lint run found issues"), Defect, "lint"},
		{"ci drift", ci("generated files are out of date"), BaseDrift, "generated-drift"},
		{"ci size", ci("bundle size 3MB"), CheckGap, "size-limit"},
		{"ci 5xx", ci("error 503 Service Unavailable"), FlakeInfra, "github-5xx"},
	}
	seen := map[Class]bool{}
	for _, c := range cases {
		r, ok := Mechanical(c.f)
		if !ok || r.Class != c.want || r.Rule != c.rule || r.Source != SourceRule {
			t.Errorf("%s: got %+v ok=%v, want %s via %s", c.name, r, ok, c.want, c.rule)
		}
		seen[r.Class] = true
	}
	if len(cases) < 20 || len(seen) < 4 {
		t.Fatalf("need >=20 cases over >=4 classes, have %d over %d", len(cases), len(seen))
	}
}

func TestMechanicalUnknown(t *testing.T) {
	for _, f := range []Failure{
		{Kind: "ci", Log: "everything is fine, strangely red"},
		{Kind: "activity", ErrType: "ApplicationError", Message: "the moon is in the wrong phase"},
	} {
		if r, ok := Mechanical(f); ok {
			t.Errorf("%+v matched %+v", f, r)
		}
	}
}

func TestParseAnswer(t *testing.T) {
	good := []struct {
		raw    string
		onMain bool
		class  Class
		conf   float64
	}{
		{`{"class":"defect","confidence":0.8,"reason":"x"}`, false, Defect, 0.8},
		{`{"class":"loop","confidence":0.9,"reason":"x"}`, false, Loop, 0.9},
		{`{"class":"loop","confidence":0.9,"reason":"x"}`, true, Unknown, 0},
		{`{"class":"flake_infra","confidence":0.9}`, true, Unknown, 0},
		{`{"class":"base_drift","confidence":0.5}`, true, BaseDrift, 0.5},
	}
	for _, g := range good {
		r, _, err := ParseAnswer(g.raw, g.onMain)
		if err != nil || r.Class != g.class || r.Confidence != g.conf || r.Source != SourceModel {
			t.Errorf("%s: %+v %v", g.raw, r, err)
		}
	}
	for _, raw := range []string{``, `defect`, `{"class":"defect"}`, `{"class":"bogus","confidence":1}`,
		`{"class":"defect","confidence":2}`, `{"class":"defect","confidence":1,"x":1}`,
		"```json\n{\"class\":\"defect\",\"confidence\":1}\n```", `{"class":"defect","confidence":1} extra`,
		`{"new_fault":{"name":"a"}}`, `{"class":"defect","confidence":1,"new_fault":{"name":"a","signature":"b"}}`} {
		if _, _, err := ParseAnswer(raw, false); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	r, nf, err := ParseAnswer(`{"new_fault":{"name":"odd","signature":"sig"}}`, false)
	if err != nil || nf == nil || r.Class != Unknown || r.Confidence != 0 || r.Fault.Name != "odd" {
		t.Errorf("new fault: %+v %v", r, err)
	}
}

type fakeAsker struct {
	out   string
	err   error
	calls int
}

func (f *fakeAsker) Ask(context.Context, string, string) (string, error) {
	f.calls++
	return f.out, f.err
}

func TestTriagerPath(t *testing.T) {
	dir := t.TempDir()
	unk := Failure{Kind: "activity", Message: "mystery"}
	m := &fakeAsker{out: `{"new_fault":{"name":"mystery","signature":"mystery"}}`}
	tr := &Triager{Model: m, State: dir}

	// A rule hit never reaches the model.
	if r := tr.Triage(context.Background(), Failure{Kind: "workflow", Message: "fix limit"}); r.Class != Loop || m.calls != 0 {
		t.Fatalf("%+v calls=%d", r, m.calls)
	}
	r := tr.Triage(context.Background(), unk)
	if m.calls != 1 || r.Source != SourceModel || r.Class != Unknown || r.Fault == nil {
		t.Fatalf("%+v", r)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "faults.jsonl"))
	if !strings.Contains(string(b), `"name":"mystery"`) {
		t.Fatalf("faults.jsonl: %q", b)
	}
	// Garbage and errors are unknown with confidence 0.
	for _, a := range []*fakeAsker{{out: "I think it is a flake"}, {err: errors.New("boom")}} {
		tr.Model = a
		if r := tr.Triage(context.Background(), unk); r.Class != Unknown || r.Confidence != 0 {
			t.Errorf("%+v", r)
		}
	}
}
