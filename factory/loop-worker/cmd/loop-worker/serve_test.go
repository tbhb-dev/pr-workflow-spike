// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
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
