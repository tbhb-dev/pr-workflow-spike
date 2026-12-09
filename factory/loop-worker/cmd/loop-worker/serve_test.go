// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
)

func TestWorkerOpts(t *testing.T) {
	off := workerOpts(&config.Config{Deployment: "d"}, worker.Options{})
	if off.DeploymentOptions.UseVersioning {
		t.Error("no build id: want an unversioned worker")
	}
	on := workerOpts(&config.Config{BuildID: "b-1", Deployment: "d"}, worker.Options{})
	d := on.DeploymentOptions
	if !d.UseVersioning || d.Version.BuildID != "b-1" || d.Version.DeploymentName != "d" ||
		d.DefaultVersioningBehavior != workflow.VersioningBehaviorPinned {
		t.Errorf("build id set: got %+v", d)
	}
}

// TestWorkflowActivitiesRegistered fails when a workflow executes an Act* name that serve.go never registers.
func TestWorkflowActivitiesRegistered(t *testing.T) {
	serve, err := os.ReadFile("serve.go")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("../../internal/workflows/*.go")
	use := regexp.MustCompile(`ExecuteActivity\([^\n]*?\b((?:wf\.|workflows\.)?Act[A-Za-z]+)\b`)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, m := range use.FindAllStringSubmatch(string(b), -1) {
			seen++
			name := m[1]
			if !strings.HasPrefix(name, "wf.") {
				name = "workflows." + strings.TrimPrefix(name, "workflows.")
			}
			if !strings.Contains(string(serve), name+":") && !strings.Contains(string(serve), "activityName("+name+")") {
				t.Errorf("activity %s is executed by a workflow but not registered in serve.go", name)
			}
		}
	}
	if seen == 0 {
		t.Fatal("found no ExecuteActivity calls; the pattern is stale")
	}
}
