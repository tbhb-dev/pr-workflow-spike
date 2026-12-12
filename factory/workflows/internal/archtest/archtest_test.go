// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	mod      = "go.tbhb.dev/tbhbdev/factory/workflows/"
	base     = "go.tbhb.dev/tbhbdev/factory/"
	temporal = "go.temporal.io/sdk"
	testify  = "github.com/stretchr/testify"
)

// rule lists what a package may import beyond the standard library. Internal paths are
// relative to the module and match exactly. External paths match as prefixes.
type rule struct{ internal, external []string }

type rules map[string]rule

// entity adds one entity's rows of the allowed-imports table. The build gets no factoryapi.
func (r rules) entity(e string, api bool) {
	wf := []string{e + "/machine", e + "/activities", "internal/contracts", "internal/ids", "internal/signals", "internal/mode",
		"internal/policy", "internal/breaker", "internal/events", "internal/github", "internal/runs"}
	act := []string{"internal/github", "internal/github/client", "internal/runs", "internal/runs/client", "internal/textwrite", "internal/events"}
	if api {
		wf = append(wf, "internal/ownership", "internal/factoryapi")
		act = append(act, "internal/factoryapi", "internal/factoryapi/client")
	}
	r[e+"/machine"] = rule{internal: []string{"internal/machine", "internal/ids", "internal/contracts", "internal/policy"}}
	r[e+"/workflow"] = rule{internal: wf, external: []string{temporal}}
	r[e+"/activities"] = rule{internal: act, external: []string{temporal + "/activity"}}
}

func table() rules {
	sup := []string{base + "support", base + "content", base + "api-clients", temporal}
	r := rules{
		"cmd/tbhbdev-workflows": {}, "internal/machine": {}, "internal/ids": {}, "internal/contracts": {}, "internal/policy": {},
		"internal/mode": {}, "internal/ownership": {}, "internal/runs": {}, "internal/archtest": {},
		"internal/policy/engine":     {internal: []string{"internal/policy"}, external: []string{"github.com/cedar-policy/cedar-go"}},
		"internal/breaker":           {external: []string{temporal}},
		"internal/events":            {external: []string{temporal}},
		"internal/github":            {internal: []string{"internal/ids"}},
		"internal/github/client":     {internal: []string{"internal/github", "internal/ids"}, external: sup},
		"internal/runs/client":       {internal: []string{"internal/runs"}, external: sup},
		"internal/factoryapi":        {internal: []string{"internal/contracts", "internal/ids", "internal/ownership"}},
		"internal/factoryapi/client": {internal: []string{"internal/factoryapi", "internal/contracts", "internal/ids", "internal/ownership"}, external: sup},
		"internal/signals":           {internal: []string{"internal/contracts"}, external: []string{temporal}},
		"internal/textwrite":         {external: []string{base + "content"}},
		"internal/wftest":            {internal: []string{"internal/ids", "internal/contracts"}, external: []string{temporal, testify}},
	}
	for _, e := range []string{"issue", "build", "pr"} {
		r.entity(e, e != "build")
	}
	return r
}

// violation returns why pkg may not import imp, or "" when it may. Test files may also import
// their own package, internal/wftest and testify.
func violation(pkg, imp string, test bool) string {
	r, ok := table()[pkg]
	if !ok {
		return "package has no rule in the allowed-imports table"
	}
	if first, _, _ := strings.Cut(imp, "/"); !strings.Contains(first, ".") {
		return "" // standard library
	}
	if test {
		r.internal = append(slices.Clone(r.internal), pkg, "internal/wftest")
		r.external = append(slices.Clone(r.external), testify)
	}
	if rel, ok := strings.CutPrefix(imp, mod); ok {
		if slices.Contains(r.internal, rel) {
			return ""
		}
		return "internal import is not in the table"
	}
	for _, a := range r.external {
		if imp == a || strings.HasPrefix(imp, a+"/") {
			return ""
		}
	}
	return "external import is not in the table"
}

func TestImportsFollowTheTable(t *testing.T) {
	seen := 0
	err := filepath.WalkDir("../..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		pkg := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(p)), "../../")
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		seen++
		for _, im := range f.Imports {
			imp := strings.Trim(im.Path.Value, `"`)
			if why := violation(pkg, imp, strings.HasSuffix(p, "_test.go")); why != "" {
				t.Errorf("%s imports %s: %s", p, imp, why)
			}
		}
		return nil
	})
	if err != nil || seen < 20 {
		t.Fatalf("walk failed or the test data is incomplete: %d files, %v", seen, err)
	}
}

func TestViolationsAreCaught(t *testing.T) {
	cases := []struct {
		pkg, imp  string
		test, bad bool
	}{
		{"issue/machine", temporal + "/workflow", false, true},
		{"issue/machine", mod + "internal/github", false, true},
		{"issue/machine", mod + "internal/policy", false, false},
		{"issue/workflow", mod + "pr/machine", false, true},
		{"issue/workflow", mod + "internal/github/client", false, true},
		{"issue/activities", mod + "internal/github/client", false, false},
		{"build/workflow", mod + "internal/factoryapi", false, true},
		{"build/activities", mod + "internal/factoryapi", false, true},
		{"pr/workflow", mod + "internal/factoryapi", false, false},
		{"internal/policy", mod + "internal/ids", false, true},
		{"internal/policy", "github.com/cedar-policy/cedar-go", false, true},
		{"internal/policy/engine", "github.com/cedar-policy/cedar-go", false, false},
		{"internal/github", base + "support/github", false, true},
		{"internal/github/client", base + "support/github", false, false},
		{"pr/machine", mod + "internal/wftest", true, false},
		{"pr/machine", mod + "internal/wftest", false, true},
		{"internal/newpkg", "fmt", false, true},
	}
	for _, c := range cases {
		if got := violation(c.pkg, c.imp, c.test) != ""; got != c.bad {
			t.Errorf("violation(%s, %s, test=%v) = %v, want %v", c.pkg, c.imp, c.test, got, c.bad)
		}
	}
}
