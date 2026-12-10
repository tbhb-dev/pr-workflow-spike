# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

# Run authorization. Input: action, principal, run_pr, run_branch, run_head_sha (what the run is bound to),
# pr, branch, head_sha (what it asks to touch). Output: data.authz.decision.
package authz

known_actions := {"report_verdict", "push", "read_review"}

# The run kind is the third segment of the SPIFFE ID; undefined when the principal is malformed.
principal_kind := m[0][1] if {
	m := regex.find_all_string_submatch_n(`^spiffe://tbhb\.dev/[a-z0-9][a-z0-9._-]{0,62}/run/(build|fix|review)/[a-z0-9][a-z0-9._-]{0,62}$`, input.principal, 1)
}

permits contains "authz-report-verdict" if {
	input.action == "report_verdict"
	principal_kind == "review"
	input.run_pr > 0
	input.run_pr == input.pr
	input.run_head_sha != ""
	input.run_head_sha == input.head_sha
}

permits contains "authz-push" if {
	input.action == "push"
	principal_kind in {"build", "fix"}
	startswith(input.branch, "agent/")
	input.run_branch == input.branch
}

permits contains "authz-read-review" if {
	input.action == "read_review"
	principal_kind == "fix"
	input.run_pr > 0
	input.run_pr == input.pr
}

forbids contains "authz-push-no-dotdot" if {
	input.action == "push"
	contains(input.branch, "..")
}

default decision := {"allow": false, "outcome": "deny", "reasons": []}

decision := {"allow": false, "outcome": "deny", "reasons": ["unknown_action"]} if {
	not input.action in known_actions
} else := {"allow": false, "outcome": "deny", "reasons": ["invalid_principal"]} if {
	not principal_kind
} else := {"allow": false, "outcome": "deny", "reasons": sort(forbids)} if {
	count(forbids) > 0
} else := {"allow": true, "outcome": "allow", "reasons": sort(permits)} if {
	count(permits) > 0
}
