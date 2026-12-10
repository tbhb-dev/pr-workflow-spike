// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
	"github.com/open-policy-agent/opa/v1/tester"
)

const repoRego = "../../../../policy/rego"

func TestRegoEmbeddedMatchesRepoPolicies(t *testing.T) {
	ents, err := os.ReadDir(repoRego)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		want, _ := os.ReadFile(repoRego + "/" + e.Name())
		got, err := regoEmbedded.ReadFile("rego/" + e.Name())
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the embedded copy differs from policy/rego; copy the file", e.Name())
		}
	}
	if got, _ := fs.Glob(regoEmbedded, "rego/*"); len(got) != len(ents) {
		t.Errorf("embedded has %d files, policy/rego has %d", len(got), len(ents))
	}
}

func TestRegoRepoDirectoryLoads(t *testing.T) {
	if _, err := NewRegoFS(os.DirFS(repoRego)); err != nil {
		t.Fatal(err)
	}
}

// The SDK runs `opa test` style unit tests (the *_test.rego files) in-process through the tester package.
func TestRegoUnitTests(t *testing.T) {
	modules := map[string]*ast.Module{}
	var data map[string]any
	ents, _ := fs.ReadDir(regoEmbedded, "rego")
	for _, e := range ents {
		b, _ := regoEmbedded.ReadFile("rego/" + e.Name())
		if strings.HasSuffix(e.Name(), ".rego") {
			m, err := ast.ParseModuleWithOpts(e.Name(), string(b), ast.ParserOptions{RegoVersion: ast.RegoV1})
			if err != nil {
				t.Fatal(err)
			}
			modules[e.Name()] = m
		} else if err := json.Unmarshal(b, &data); err != nil {
			t.Fatal(err)
		}
	}
	ch, err := tester.NewRunner().SetStore(inmem.NewFromObject(data)).Run(context.Background(), modules)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for r := range ch {
		n++
		if !r.Pass() {
			t.Errorf("%s: fail=%v error=%v", r.Name, r.Fail, r.Error)
		}
	}
	if n < 20 {
		t.Errorf("ran %d rego tests, want at least 20", n)
	}
}

func TestRegoMalformedInputIsAnError(t *testing.T) {
	e, err := NewRego()
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]struct {
		k  Kind
		in map[string]any
	}{
		"paths not a list":     {KindTier, map[string]any{"paths": "docs/a.md"}},
		"negative additions":   {KindTier, map[string]any{"paths": []any{"docs/a.md"}, "additions": -1.0}},
		"bad rerun source":     {KindRerun, map[string]any{"class": "defect", "source": "oracle"}},
		"confidence above one": {KindRerun, map[string]any{"class": "defect", "source": "model", "confidence": 8.0}},
		"unknown kind":         {Kind("nope"), map[string]any{}},
		"merge tier0 not bool": {KindMerge, map[string]any{"tier0": "yes"}},
	} {
		if _, err := e.Decide(context.Background(), in.k, in.in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestRegoRejectsBrokenPolicy(t *testing.T) {
	fsys := fstest.MapFS{"rerun_data.json": {Data: []byte(`{}`)}}
	for _, k := range Kinds {
		src, _ := regoEmbedded.ReadFile("rego/" + string(k) + ".rego")
		if k == KindTier {
			src = append(src, "\nbroken if {\n"...)
		}
		fsys[string(k)+".rego"] = &fstest.MapFile{Data: src}
	}
	if _, err := NewRegoFS(fsys); err == nil {
		t.Error("want a load error for a policy that does not parse")
	}
}

// The class table is data: the same engine and policy decide differently once the table changes.
func TestRegoClassTableIsData(t *testing.T) {
	fsys := fstest.MapFS{}
	for _, n := range []string{"authz", "tier", "merge", "rerun"} {
		b, _ := regoEmbedded.ReadFile("rego/" + n + ".rego")
		fsys[n+".rego"] = &fstest.MapFile{Data: b}
	}
	fsys["rerun_data.json"] = &fstest.MapFile{Data: []byte(`{"rerun":{"min_confidence":0.8,"classes":{"oom":"flaky"}}}`)}
	e, err := NewRegoFS(fsys)
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"class": "oom", "source": "rule"}
	d, err := e.Decide(context.Background(), KindRerun, in)
	if err != nil || d.Outcome != OutcomeRerun {
		t.Errorf("new class: got %+v, %v", d, err)
	}
	in["class"] = "defect" // no longer in the table
	if d, _ = e.Decide(context.Background(), KindRerun, in); d.Outcome != OutcomeIncident {
		t.Errorf("dropped class: got %+v", d)
	}
}

func TestRegoExplain(t *testing.T) {
	e, err := NewRego()
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"paths": []any{"policy/rego/authz.rego"}, "additions": 1.0}
	d, trace, err := e.Explain(context.Background(), KindTier, in)
	if err != nil {
		t.Fatal(err)
	}
	if d.Outcome != OutcomeModelReview || !strings.Contains(trace, "tier-never-policy-dir") {
		t.Errorf("trace does not explain the decision:\n%s", trace)
	}
}

func BenchmarkDecideBothEngines(b *testing.B) {
	engines, err := Engines()
	if err != nil {
		b.Fatal(err)
	}
	pick := map[Kind]string{
		KindAuthz: "review run reports verdict for own pr and head",
		KindTier:  "docs and top-level markdown together",
		KindMerge: "green ci and a GO from a different run and model",
		KindRerun: "second flake_infra failure of the job and commit is a fix run",
	}
	cf := loadCases(b)
	for _, k := range Kinds {
		for _, c := range cf.Cases {
			if c.Kind != k || c.Name != pick[k] {
				continue
			}
			for _, e := range engines {
				b.Run(string(k)+"/"+e.Name(), func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						if _, err := e.Decide(context.Background(), k, c.Input); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
