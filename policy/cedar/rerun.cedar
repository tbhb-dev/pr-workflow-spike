// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// A rule-sourced class is used as is. A model-sourced class counts only when it is defect or check_gap at
// confidence >= 0.8; any other model-sourced class is treated as unknown, which is an incident.

@id("rerun-flake-infra")
permit (principal, action == Action::"outcome_rerun", resource)
when { context.source == "rule" && context.class == "flake_infra" && context.prior_attempts == 0 };

@id("rerun-base-drift-first")
permit (principal, action == Action::"outcome_rerun", resource)
when {
    context.source == "rule" && context.class == "base_drift" &&
    context.prior_attempts == 0 && context.main_same_class == 0
};

@id("fix-run-repeat")
permit (principal, action == Action::"outcome_fix_run", resource)
when {
    context.source == "rule" && (context.class == "flake_infra" || context.class == "base_drift") &&
    context.prior_attempts == 1
};

@id("fix-run-base-drift-on-main")
permit (principal, action == Action::"outcome_fix_run", resource)
when {
    context.source == "rule" && context.class == "base_drift" &&
    context.prior_attempts == 0 && context.main_same_class > 0
};

@id("fix-run-deterministic")
permit (principal, action == Action::"outcome_fix_run", resource)
when {
    (context.class == "defect" || context.class == "check_gap") && !context.on_main &&
    (context.source == "rule" || (context.source == "model" && context.confidence.greaterThanOrEqual(decimal("0.8"))))
};

@id("fix-forward-on-main")
permit (principal, action == Action::"outcome_fix_forward", resource)
when {
    (context.class == "defect" || context.class == "check_gap") && context.on_main &&
    (context.source == "rule" || (context.source == "model" && context.confidence.greaterThanOrEqual(decimal("0.8"))))
};

@id("incident-repeat")
permit (principal, action == Action::"outcome_incident", resource)
when {
    context.source == "rule" && (context.class == "flake_infra" || context.class == "base_drift") &&
    context.prior_attempts >= 2
};

@id("incident-unknown")
permit (principal, action == Action::"outcome_incident", resource)
when {
    !(["defect", "check_gap", "flake_infra", "base_drift", "loop"].contains(context.class)) ||
    (context.source == "model" &&
        !((context.class == "defect" || context.class == "check_gap") &&
          context.confidence.greaterThanOrEqual(decimal("0.8"))))
};

@id("none-loop")
permit (principal, action == Action::"outcome_none", resource)
when { context.source == "rule" && context.class == "loop" };
