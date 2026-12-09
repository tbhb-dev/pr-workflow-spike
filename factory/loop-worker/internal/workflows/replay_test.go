// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
)

// TestReplayGoldenHistories replays histories exported from real executions (testdata/histories) against the
// current workflow code. A change that alters command order for work in flight fails here, in its own PR,
// before it can strand a running workflow. Replay rule: see "Changing workflow code" in
// deploy/spike/README.md. To add a history: deploy/spike/export-history.sh.
func TestReplayGoldenHistories(t *testing.T) {
	files, err := filepath.Glob("testdata/histories/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden histories found (%v)", err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(PR)
			r.RegisterWorkflow(Run)
			r.RegisterWorkflow(Build)
			r.RegisterWorkflow(Probe)
			r.RegisterWorkflow(Cap)
			r.RegisterWorkflow(Intake)
			r.RegisterWorkflow(Admission)
			r.RegisterWorkflow(WrongHost)
			r.RegisterWorkflow(Router)
			if err := r.ReplayWorkflowHistoryFromJSONFile(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), f); err != nil {
				t.Fatalf("replay %s: %v", f, err)
			}
		})
	}
}
