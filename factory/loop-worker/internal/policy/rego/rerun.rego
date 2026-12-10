# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

# What to do about a failed job. Input: class, source ("rule" or "model"), confidence, prior_attempts,
# main_same_class, on_main. The class table and the confidence floor are data (rerun_data.json), not policy.
# Output: data.rerun.matches, a set of {outcome, id}; the engine requires exactly one outcome.
package rerun

# Undefined for a class the table does not know, which is an incident.
class_kind := data.rerun.classes[input.class]

# A rule-sourced class is used as is; a model-sourced one only when it is a deterministic class at or above
# the confidence floor.
trusted if input.source == "rule"

trusted if {
	input.source == "model"
	class_kind == "deterministic"
	input.confidence >= data.rerun.min_confidence
}

matches contains {"outcome": "rerun", "id": "rerun-flake-infra"} if {
	input.source == "rule"
	class_kind == "flaky"
	input.prior_attempts == 0
}

matches contains {"outcome": "rerun", "id": "rerun-base-drift-first"} if {
	input.source == "rule"
	class_kind == "drift"
	input.prior_attempts == 0
	input.main_same_class == 0
}

matches contains {"outcome": "fix_run", "id": "fix-run-repeat"} if {
	input.source == "rule"
	class_kind in {"flaky", "drift"}
	input.prior_attempts == 1
}

matches contains {"outcome": "fix_run", "id": "fix-run-base-drift-on-main"} if {
	input.source == "rule"
	class_kind == "drift"
	input.prior_attempts == 0
	input.main_same_class > 0
}

matches contains {"outcome": "fix_run", "id": "fix-run-deterministic"} if {
	class_kind == "deterministic"
	trusted
	not input.on_main
}

matches contains {"outcome": "fix_forward", "id": "fix-forward-on-main"} if {
	class_kind == "deterministic"
	trusted
	input.on_main
}

matches contains {"outcome": "incident", "id": "incident-repeat"} if {
	input.source == "rule"
	class_kind in {"flaky", "drift"}
	input.prior_attempts >= 2
}

matches contains {"outcome": "incident", "id": "incident-unknown"} if not class_kind

matches contains {"outcome": "incident", "id": "incident-unknown"} if {
	input.source == "model"
	not trusted
}

matches contains {"outcome": "none", "id": "none-loop"} if {
	input.source == "rule"
	class_kind == "loop"
}
