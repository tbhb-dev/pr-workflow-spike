// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

type caseFile struct {
	Cases []struct {
		Name  string         `json:"name"`
		Kind  Kind           `json:"kind"`
		Input map[string]any `json:"input"`
		Want  struct {
			Outcome string `json:"outcome"`
			Allow   bool   `json:"allow"`
		} `json:"want"`
	} `json:"cases"`
}

// casesPath is the shared case table at the repository root; the Rego engine runs the same file.
const casesPath = "../../../../policy/testdata/cases.json"

func loadCases(t testing.TB) caseFile {
	t.Helper()
	b, err := os.ReadFile(casesPath)
	if err != nil {
		t.Fatal(err)
	}
	var cf caseFile
	if err := json.Unmarshal(b, &cf); err != nil {
		t.Fatal(err)
	}
	return cf
}

func TestCasesAgainstEveryEngine(t *testing.T) {
	engines, err := Engines()
	if err != nil {
		t.Fatal(err)
	}
	if len(engines) == 0 {
		t.Fatal("no engine registered")
	}
	cf := loadCases(t)
	perKind := map[Kind]int{}
	for _, c := range cf.Cases {
		perKind[c.Kind]++
	}
	for _, k := range Kinds {
		if perKind[k] < 8 {
			t.Errorf("kind %s has %d cases, want at least 8", k, perKind[k])
		}
	}
	for _, e := range engines {
		for _, c := range cf.Cases {
			t.Run(e.Name()+"/"+string(c.Kind)+"/"+c.Name, func(t *testing.T) {
				d, err := e.Decide(context.Background(), c.Kind, c.Input)
				if err != nil {
					t.Fatal(err)
				}
				if d.Outcome != c.Want.Outcome || d.Allow != c.Want.Allow {
					t.Errorf("got outcome %q allow %v (reasons %v), want %q %v", d.Outcome, d.Allow, d.Reasons, c.Want.Outcome, c.Want.Allow)
				}
				if len(d.Reasons) == 0 || d.Log.Engine != e.Name() || d.Log.Kind != c.Kind || d.Log.Outcome != d.Outcome || len(d.Log.InputHash) != 64 {
					t.Errorf("incomplete decision log: %+v", d)
				}
			})
		}
	}
}

func TestMalformedInputIsAnError(t *testing.T) {
	e, err := NewCedar()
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
