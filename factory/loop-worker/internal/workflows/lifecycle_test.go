// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import "testing"

func TestMainStepResult(t *testing.T) {
	for stage, want := range map[string]string{"main-red": "red", "main-broken": "red", "main-unknown": "unknown"} {
		if got := mainStepResult(stage); got != want {
			t.Errorf("%s: got %s want %s", stage, got, want)
		}
	}
}

func TestLifeStateDid(t *testing.T) {
	l := &LifeState{Emitted: []string{"merged"}}
	if !l.did("merged") || l.did("done") {
		t.Fatal("did() wrong")
	}
}
