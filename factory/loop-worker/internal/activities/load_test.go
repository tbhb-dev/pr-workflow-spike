// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"testing"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/launcher"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/lease"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// specLauncher records the spec it is asked to launch and rejects it, so RunHarness returns at once.
type specLauncher struct{ spec launcher.Spec }

func (s *specLauncher) Launch(_ context.Context, sp launcher.Spec) error {
	s.spec = sp
	return launcher.ErrRejected
}
func (s *specLauncher) Status(context.Context, string) (launcher.Status, error) {
	return launcher.Status{}, nil
}
func (s *specLauncher) Kill(context.Context, string) error { return nil }

func TestRunHarnessLoadModel(t *testing.T) {
	cases := []struct {
		profile wf.Profile
		load    bool
		want    string
	}{
		{wf.ProfileBuild, false, "claude-sonnet-5-5"},
		{wf.ProfileFix, false, "claude-sonnet-5-5"},
		{wf.ProfileReview, false, "claude-opus-5-5"},
		{wf.ProfileBuild, true, "claude-haiku-5-5"},
		{wf.ProfileFix, true, "claude-haiku-5-5"},
		{wf.ProfileReview, true, "claude-haiku-5-5"},
	}
	for _, c := range cases {
		leases := lease.New(t.TempDir(), 5, 100, 0, time.Minute)
		if _, err := leases.Claim("k", "b"); err != nil {
			t.Fatal(err)
		}
		sl := &specLauncher{}
		a := &A{Cfg: &config.Config{AgentHosts: []string{"h"}}, Leases: leases, Launcher: sl}
		_, _ = a.RunHarness(context.Background(), wf.HarnessRequest{Key: "k", Name: "spike-k", Profile: c.profile, Branch: "b", Load: c.load})
		if sl.spec.Model != c.want || sl.spec.Load != c.load {
			t.Errorf("%s load=%v: model %q load %v, want %q", c.profile, c.load, sl.spec.Model, sl.spec.Load, c.want)
		}
	}
}

func TestLoadLabelNeedsSpikeLoad(t *testing.T) {
	labels := []string{"ready", "load"}
	t.Setenv("SPIKE_LOAD", "")
	if loadIssue(labels) {
		t.Error("with SPIKE_LOAD unset the load label must set nothing")
	}
	t.Setenv("SPIKE_LOAD", "1")
	if !loadIssue(labels) || loadIssue([]string{"ready"}) {
		t.Error("with SPIKE_LOAD=1 only the load label selects load")
	}
}
