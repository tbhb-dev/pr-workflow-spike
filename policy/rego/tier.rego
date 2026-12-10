# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

# Tier 0: the auto-reviews App may approve alone. Input: paths, additions, deletions, labels.
# Rego has quantifiers, so the aggregation over paths lives here (Cedar does it in Go).
# Output: data.tier.decision.
package tier

doc_path(p) if {
	startswith(p, "docs/")
	not contains(p, "..")
}

doc_path(p) if {
	endswith(p, ".md")
	not contains(p, "/")
	not contains(p, "..")
}

never contains "tier-never-policy-dir" if {
	some p in input.paths
	startswith(p, "policy/")
}

never contains "tier-never-policy-dir" if {
	some p in input.paths
	contains(p, "/policy/")
}

never contains "tier-never-policy-files" if {
	some p in input.paths
	some ext in [".cedar", ".cedarschema", ".rego"]
	endswith(p, ext)
}

never contains "tier-never-github" if {
	some p in input.paths
	startswith(p, ".github/")
}

never contains "tier-never-factory-go" if {
	some p in input.paths
	startswith(p, "factory/")
	endswith(p, ".go")
}

never contains "tier-never-build-pins" if {
	some p in input.paths
	startswith(p, "MODULE.bazel")
}

never contains "tier-never-build-pins" if {
	some p in input.paths
	contains(p, "/MODULE.bazel")
}

never contains "tier-never-build-pins" if {
	some p in input.paths
	some f in ["go.mod", "go.sum"]
	p == f
}

never contains "tier-never-build-pins" if {
	some p in input.paths
	some f in ["go.mod", "go.sum"]
	endswith(p, concat("", ["/", f]))
}

never contains "tier-never-deploy" if {
	some p in input.paths
	startswith(p, "deploy/")
}

tier0 if {
	count(input.paths) > 0
	every p in input.paths {
		doc_path(p)
	}
	input.additions + input.deletions <= 40
	not "needs-model-review" in input.labels
	count(never) == 0
}

default decision := {"allow": false, "outcome": "model_review", "reasons": []}

decision := {"allow": true, "outcome": "tier0", "reasons": ["tier-0"]} if {
	tier0
} else := {"allow": false, "outcome": "model_review", "reasons": array.concat(sort(never), ["tier-never-0"])} if {
	count(never) > 0
}
