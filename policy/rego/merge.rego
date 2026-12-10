# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

# Merge gate. Input: head_sha, ci_conclusion, ci_head_sha, maker_run_id, maker_model, review_verdict,
# review_head_sha, review_run_id, review_model, tier0, app_approved_head_sha. Output: data.merge.decision.
package merge

ci_green if {
	input.head_sha != ""
	input.ci_conclusion == "success"
	input.ci_head_sha == input.head_sha
}

permits contains "merge-model-review-go" if {
	input.review_verdict == "GO"
	input.review_head_sha == input.head_sha
	input.review_run_id != ""
	input.review_run_id != input.maker_run_id
	input.review_model != ""
	input.review_model != input.maker_model
}

permits contains "merge-tier0-app-approval" if {
	input.tier0
	input.app_approved_head_sha == input.head_sha
	input.review_run_id == ""
}

default decision := {"allow": false, "outcome": "deny", "reasons": []}

decision := {"allow": false, "outcome": "deny", "reasons": ["merge-ci-green-at-head"]} if {
	not ci_green
} else := {"allow": true, "outcome": "allow", "reasons": sort(permits)} if {
	count(permits) > 0
}
