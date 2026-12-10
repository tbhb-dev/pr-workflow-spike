# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

package rerun_test

import data.rerun

flake := {"class": "flake_infra", "source": "rule", "confidence": 0, "prior_attempts": 0, "main_same_class": 0, "on_main": false}

outcomes(i) := {m.outcome | some m in rerun.matches with input as i}

test_first_flake_reruns if outcomes(flake) == {"rerun"}

test_second_flake_fix_run if outcomes(object.union(flake, {"prior_attempts": 1})) == {"fix_run"}

test_third_flake_incident if outcomes(object.union(flake, {"prior_attempts": 2})) == {"incident"}

test_model_defect_needs_confidence if {
	d := object.union(flake, {"class": "defect", "source": "model"})
	outcomes(object.union(d, {"confidence": 0.9})) == {"fix_run"}
	outcomes(object.union(d, {"confidence": 0.79})) == {"incident"}
}

# The table is data: a new class is a data change, and the policy follows.
test_data_adds_a_class if outcomes(object.union(flake, {"class": "oom"})) == {"rerun"} with data.rerun.classes as object.union(data.rerun.classes, {"oom": "flaky"})

test_unknown_class_incident if outcomes(object.union(flake, {"class": "weird"})) == {"incident"}
