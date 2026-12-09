// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package webhook

import "testing"

// A merge group's workflow run carries no pull request: the queue ref names it.
func TestReduceQueueRefWorkflowRun(t *testing.T) {
	body := `{"action":"completed","repository":{"full_name":"o/r"},"workflow_run":{"id":99,"conclusion":"failure","head_sha":"abc","head_branch":"gh-readonly-queue/main/pr-46-abc","pull_requests":[]}}`
	ev, err := Reduce("d", "workflow_run", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if ev.PR != 46 || ev.RunID != 99 || ev.Conclusion != "failure" || ev.Branch != "gh-readonly-queue/main/pr-46-abc" {
		t.Fatalf("%+v", ev)
	}
}

func TestReduceDequeuedReason(t *testing.T) {
	body := `{"action":"dequeued","reason":"failed checks","repository":{"full_name":"o/r"},"pull_request":{"number":46,"head":{"sha":"h","ref":"agent/x"}}}`
	ev, err := Reduce("d", "pull_request", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Action != "dequeued" || ev.Reason != "failed checks" || ev.PR != 46 {
		t.Fatalf("%+v", ev)
	}
}
