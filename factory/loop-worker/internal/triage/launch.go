// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package triage

import (
	"context"
	"fmt"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/launcher"
)

// Launched asks the model through the spike launcher: a triage run (Haiku-class, single shot, nothing
// published) whose log is the answer.
type Launched struct {
	L       launcher.Launcher
	Log     func(name string) (string, error) // launcher.Local.Log
	Repo    string
	Poll    time.Duration
	Timeout time.Duration
}

func (a *Launched) Ask(ctx context.Context, name, brief string) (string, error) {
	err := a.L.Launch(ctx, launcher.Spec{Name: name, Host: "local", Repo: a.Repo, Harness: "claude", Model: launcher.TriageModel,
		Effort: "low", Profile: launcher.ProfileTriage, Reason: "triage", Brief: brief})
	if err != nil {
		return "", err
	}
	poll, limit := a.Poll, a.Timeout
	if poll <= 0 {
		poll = 3 * time.Second
	}
	if limit <= 0 {
		limit = 5 * time.Minute
	}
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		st, err := a.L.Status(ctx, name)
		if err != nil {
			return "", err
		}
		if st.Phase == "ended" {
			if st.ExitCode != "0" {
				return "", fmt.Errorf("triage run exited %s", st.ExitCode)
			}
			return a.Log(name)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(poll):
		}
	}
	return "", fmt.Errorf("triage run %s timed out", name)
}
