# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

package tier_test

import data.tier

base := {"paths": ["docs/a.md"], "additions": 3, "deletions": 1, "labels": []}

test_docs_are_tier0 if tier.decision.outcome == "tier0" with input as base

test_too_many_lines if tier.decision.outcome == "model_review" with input as object.union(base, {"additions": 41})

test_label_blocks if tier.decision.outcome == "model_review" with input as object.union(base, {"labels": ["needs-model-review"]})

test_policy_file_never if "tier-never-policy-files" in tier.decision.reasons with input as object.union(base, {"paths": ["docs/a.md", "x/y.rego"]})

test_no_paths if tier.decision.outcome == "model_review" with input as object.union(base, {"paths": []})
