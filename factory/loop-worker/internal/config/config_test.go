// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package config

import "testing"

func TestParseBuildID(t *testing.T) {
	for _, tc := range []struct{ build, dep, wantVer, wantDep string }{
		{"", "", "spike-1", "spike-loop"},
		{"b-abc123", "", "b-abc123", "spike-loop"},
		{"b-abc123", "other", "b-abc123", "other"},
	} {
		t.Setenv("SPIKE_BUILD_ID", tc.build)
		t.Setenv("SPIKE_DEPLOYMENT", tc.dep)
		t.Setenv("SPIKE_STATE_DIR", t.TempDir())
		c, err := Parse([]string{"--worker"})
		if err != nil {
			t.Fatal(err)
		}
		if c.BuildID != tc.build || c.Version != tc.wantVer || c.Deployment != tc.wantDep {
			t.Errorf("%+v: got build=%q version=%q deployment=%q", tc, c.BuildID, c.Version, c.Deployment)
		}
	}
}
