// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// unbounded lists the workflow functions that wait without a timer today. Each is a gap to close, not a
// precedent: a function not listed here fails the check below until its waits have a deadline.
var unbounded = map[string]string{
	"Intake":   "waits on admission and the build child; deadline and reconcile not yet added",
	"Router":   "singleton: receives events forever by design",
	"runChild": "waits on a run child; the child bounds itself with RunDeadline, heartbeat reconcile not yet added",
	"Build":    "waits on run children; same gap as runChild",
	"Probe":    "waits on a run child; same gap as runChild",
	"sizeGate": "waits on the sizing run child and the stack start; same gap as runChild",
}

// TestEveryWaitHasATimer fails when a workflow function waits (selector, channel receive, Await, child result)
// and contains no timer (workflow.NewTimer or workflow.Sleep) and is not listed in unbounded.
func TestEveryWaitHasATimer(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources (%v)", err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			waits, timers := waitsAndTimers(fn.Body)
			_, listed := unbounded[fn.Name.Name]
			switch {
			case len(waits) > 0 && timers == 0 && !listed:
				t.Errorf("%s: %s waits (%s) with no timer; add a deadline that reconciles, or list it in unbounded with a reason",
					f, fn.Name.Name, strings.Join(waits, ", "))
			case listed && (len(waits) == 0 || timers > 0):
				t.Errorf("%s: %s is listed in unbounded but %d waits and %d timers; remove it from the list", f, fn.Name.Name, len(waits), timers)
			}
		}
	}
}

func waitsAndTimers(body *ast.BlockStmt) (waits []string, timers int) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch name := sel.Sel.Name; name {
		case "NewTimer", "Sleep":
			timers++
		case "Select", "Receive", "Await":
			waits = append(waits, name)
		case "Get":
			// future.Get on a child workflow: the chain's receiver is ExecuteChildWorkflow(...).
			if inner, ok := sel.X.(*ast.CallExpr); ok {
				if is, ok := inner.Fun.(*ast.SelectorExpr); ok && is.Sel.Name == "ExecuteChildWorkflow" {
					waits = append(waits, "child.Get")
				}
			}
		}
		return true
	})
	return waits, timers
}

// The check itself: a wait with no timer is seen, a wait beside a timer is bounded.
func TestWaitDetector(t *testing.T) {
	count := func(src string) (int, int) {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+src, 0)
		if err != nil {
			t.Fatal(err)
		}
		w, tm := waitsAndTimers(f.Decls[0].(*ast.FuncDecl).Body)
		return len(w), tm
	}
	if w, tm := count("func f() { ch.Receive(ctx, &v) }"); w != 1 || tm != 0 {
		t.Fatalf("bare receive: waits=%d timers=%d", w, tm)
	}
	if w, tm := count("func f() { sel.Select(ctx); workflow.NewTimer(ctx, d) }"); w != 1 || tm != 1 {
		t.Fatalf("select with timer: waits=%d timers=%d", w, tm)
	}
}
