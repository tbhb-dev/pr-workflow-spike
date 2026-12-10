# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

package authz_test

import data.authz

review := "spiffe://tbhb.dev/h1/run/review/r1"

own := {"action": "report_verdict", "principal": review, "run_pr": 42, "run_branch": "agent/x", "run_head_sha": "a1", "pr": 42, "branch": "agent/x", "head_sha": "a1"}

test_review_reports_own_verdict if authz.decision.allow with input as own

test_review_other_pr_denied if not authz.decision.allow with input as object.union(own, {"pr": 43})

test_unknown_action if authz.decision.reasons == ["unknown_action"] with input as object.union(own, {"action": "delete"})

test_bad_principal if authz.decision.reasons == ["invalid_principal"] with input as object.union(own, {"principal": "spiffe://tbhb.dev/h1/run/42"})

test_push_dotdot_forbidden if {
	req := {"action": "push", "principal": "spiffe://tbhb.dev/h1/run/build/b1", "run_branch": "agent/../x", "branch": "agent/../x"}
	authz.decision.reasons == ["authz-push-no-dotdot"] with input as req
}
