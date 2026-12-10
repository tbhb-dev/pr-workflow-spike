// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const repoPolicies = "../../../../policy/cedar"

func TestEmbeddedMatchesRepoPolicies(t *testing.T) {
	ents, err := os.ReadDir(repoPolicies)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		want, _ := os.ReadFile(repoPolicies + "/" + e.Name())
		got, err := embedded.ReadFile("cedar/" + e.Name())
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the embedded copy differs from policy/cedar; copy the file", e.Name())
		}
	}
	if got, _ := fs.Glob(embedded, "cedar/*"); len(got) != len(ents) {
		t.Errorf("embedded has %d files, policy/cedar has %d", len(got), len(ents))
	}
}

func TestRepoDirectoryLoads(t *testing.T) {
	if _, err := NewCedarFS(os.DirFS(repoPolicies)); err != nil {
		t.Fatal(err)
	}
}

// Every case request and its entities must also type-check against the schema.
func TestCasesValidateAgainstSchema(t *testing.T) {
	c, err := NewCedar()
	if err != nil {
		t.Fatal(err)
	}
	c.checkRequests = true
	for _, tc := range loadCases(t).Cases {
		if _, err := c.Decide(context.Background(), tc.Kind, tc.Input); err != nil {
			t.Errorf("%s: %v", tc.Name, err)
		}
	}
}

// The validator must reject policies that do not match the schema.
func TestSchemaRejectsBadPolicies(t *testing.T) {
	schemaSrc, _ := embedded.ReadFile("cedar/schema.cedarschema")
	for name, policy := range map[string]string{
		"unknown attribute": `@id("x") permit (principal, action == Action::"push", resource) when { principal.owner == "a" };`,
		"wrong type":        `@id("x") permit (principal, action == Action::"push", resource) when { principal.pr == "42" };`,
		"unknown action":    `@id("x") permit (principal, action == Action::"deploy", resource);`,
		"wrong principal":   `@id("x") permit (principal is Service, action == Action::"push", resource);`,
		"missing id":        `permit (principal, action == Action::"push", resource);`,
	} {
		_, err := NewCedarFS(fstest.MapFS{
			"schema.cedarschema": {Data: schemaSrc},
			"p.cedar":            {Data: []byte(policy)},
		})
		if err == nil {
			t.Errorf("%s: want a load error", name)
		}
	}
}

// Cedar has no SMT analysis here, so "this change only narrows" is checked over a bounded input set: the case
// table plus every single-field substitution of a value seen elsewhere in the same kind.
func narrows(t *testing.T, oldC, newC *Cedar) (widened []string) {
	t.Helper()
	cf := loadCases(t)
	values := map[Kind]map[string][]any{}
	for _, c := range cf.Cases {
		if values[c.Kind] == nil {
			values[c.Kind] = map[string][]any{}
		}
		for k, v := range c.Input {
			values[c.Kind][k] = append(values[c.Kind][k], v)
		}
	}
	check := func(k Kind, in map[string]any) {
		a, errA := oldC.Decide(context.Background(), k, in)
		b, errB := newC.Decide(context.Background(), k, in)
		if errA != nil || errB != nil {
			t.Fatalf("%v %v", errA, errB)
		}
		if b.Allow && !a.Allow || a.Outcome != b.Outcome && b.Outcome == OutcomeAllow {
			widened = append(widened, string(k)+": "+b.Outcome)
		}
	}
	for _, c := range cf.Cases {
		check(c.Kind, c.Input)
		for key, vs := range values[c.Kind] {
			for _, v := range vs {
				in := map[string]any{}
				for k, x := range c.Input {
					in[k] = x
				}
				in[key] = v
				check(c.Kind, in)
			}
		}
	}
	return widened
}

func TestNarrowingCheck(t *testing.T) {
	base, err := NewCedar()
	if err != nil {
		t.Fatal(err)
	}
	edit := func(file, from, to string) *Cedar {
		fsys := fstest.MapFS{}
		ents, _ := fs.ReadDir(embedded, "cedar")
		for _, e := range ents {
			b, _ := embedded.ReadFile("cedar/" + e.Name())
			s := string(b)
			if e.Name() == file {
				if !strings.Contains(s, from) {
					t.Fatalf("%s lacks %q", file, from)
				}
				s = strings.Replace(s, from, to, 1)
			}
			fsys[e.Name()] = &fstest.MapFile{Data: []byte(s)}
		}
		c, err := NewCedarFS(fsys)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if w := narrows(t, base, edit("tier.cedar", "context.lines <= 40", "context.lines <= 20")); len(w) != 0 {
		t.Errorf("a stricter size limit reported as widening: %v", w[:1])
	}
	if w := narrows(t, base, edit("tier.cedar", "context.lines <= 40", "context.lines <= 80")); len(w) == 0 {
		t.Error("a looser size limit was not reported as widening")
	}
	if w := narrows(t, base, edit("authz.cedar", "principal.kind == \"fix\" && principal.pr > 0", "principal.pr > 0")); len(w) == 0 {
		t.Error("letting every run read reviews was not reported as widening")
	}
}

func BenchmarkDecide(b *testing.B) {
	e, err := NewCedar()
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
			if c.Kind == k && c.Name == pick[k] {
				b.Run(string(k), func(b *testing.B) {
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
