// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package runid

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFormatParse(t *testing.T) {
	id, err := Format("spikehost-a", "spike-1a2b3c")
	if err != nil || id != "spiffe://tbhb.dev/spikehost-a/run/spike-1a2b3c" {
		t.Fatalf("got %q %v", id, err)
	}
	h, r, err := Parse(id)
	if err != nil || h != "spikehost-a" || r != "spike-1a2b3c" {
		t.Fatalf("parse: %q %q %v", h, r, err)
	}
	for _, bad := range []string{
		"", "https://tbhb.dev/h/run/r", "spiffe://other.dev/h/run/r", "spiffe://tbhb.dev/h/run/r/x",
		"spiffe://tbhb.dev/h/svc/r", "spiffe://tbhb.dev/h/run/", "spiffe://tbhb.dev//run/r",
		"spiffe://tbhb.dev/h/run/..", "spiffe://tbhb.dev/h/run/r?x=1", "spiffe://tbhb.dev/h/run/r#f",
		"spiffe://u@tbhb.dev/h/run/r", "spiffe://tbhb.dev:8080/h/run/r", "spiffe://tbhb.dev/h/run/R",
	} {
		if _, _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
	if _, err := Format("a/b", "r"); err == nil {
		t.Error("Format accepted a slash in the host")
	}
}

func TestParseKey(t *testing.T) {
	s, pr, n, err := ParseKey("o/r/21/review/3-77")
	if err != nil || s != "review" || pr != 21 || n != 3 {
		t.Fatalf("%q %d %d %v", s, pr, n, err)
	}
	s, pr, n, err = ParseKey("o/r/issue-6/build/2")
	if err != nil || s != "build" || pr != 0 || n != 2 {
		t.Fatalf("build: %q %d %d %v", s, pr, n, err)
	}
	for _, bad := range []string{"", "o/r/x/review/1", "o/r/21/review/x", "o/r/21/review"} {
		if _, _, _, err := ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q) accepted", bad)
		}
	}
}

func TestResolve(t *testing.T) {
	d := t.TempDir()
	r := &Registry{Dir: filepath.Join(d, "identities"), RunsDir: filepath.Join(d, "runs")}
	rec, tok, err := r.Mint("h", "run-a", "o/r/1/fix/1", Binding{Step: "fix", Workflow: "pr/o/r/1", PR: 1, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.Resolve(rec.ID, tok); err != nil || got.RunID != "run-a" || got.PR != 1 {
		t.Fatalf("resolve: %+v %v", got, err)
	}
	if _, err := r.Resolve(rec.ID, "nope"); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("wrong bearer: %v", err)
	}
	if _, err := r.Resolve("spiffe://tbhb.dev/h/run/ghost", tok); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("unknown run: %v", err)
	}
	// another run's bearer does not authenticate this ID
	_, tokB, _ := r.Mint("h", "run-b", "o/r/2/fix/1", Binding{Step: "fix", Workflow: "pr/o/r/2", PR: 2, Attempt: 1})
	if _, err := r.Resolve(rec.ID, tokB); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("cross bearer: %v", err)
	}
	// the exit file ends the run without anyone calling End
	_ = os.MkdirAll(filepath.Join(r.RunsDir, "run-a"), 0o755)
	_ = os.WriteFile(filepath.Join(r.RunsDir, "run-a", "exit"), []byte("0\n"), 0o644)
	if _, err := r.Resolve(rec.ID, tok); !errors.Is(err, ErrEnded) {
		t.Errorf("exit file: %v", err)
	}
	// End works on its own too, and twice
	if err := r.End("run-b"); err != nil || r.End("run-b") != nil || r.End("ghost") != nil {
		t.Fatal("End")
	}
	if _, err := r.Resolve("spiffe://tbhb.dev/h/run/run-b", tokB); !errors.Is(err, ErrEnded) {
		t.Errorf("End: %v", err)
	}
	st, _ := os.Stat(filepath.Join(r.Dir, "run-a.json"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
}
