# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

package merge_test

import data.merge

go := {"head_sha": "h", "ci_conclusion": "success", "ci_head_sha": "h", "maker_run_id": "r1", "maker_model": "m1", "review_verdict": "GO", "review_head_sha": "h", "review_run_id": "r2", "review_model": "m2", "tier0": false, "app_approved_head_sha": ""}

test_go_merges if merge.decision.allow with input as go

test_red_ci_denies if not merge.decision.allow with input as object.union(go, {"ci_conclusion": "failure"})

test_same_model_denies if not merge.decision.allow with input as object.union(go, {"review_model": "m1"})

test_tier0_approval if merge.decision.allow with input as object.union(go, {"tier0": true, "app_approved_head_sha": "h", "review_run_id": "", "review_model": ""})
