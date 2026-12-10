// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

@id("merge-ci-green-at-head")
forbid (principal, action == Action::"merge", resource)
unless { context.head_sha != "" && context.ci_conclusion == "success" && context.ci_head_sha == context.head_sha };

@id("merge-model-review-go")
permit (principal, action == Action::"merge", resource)
when {
    context.review_verdict == "GO" && context.review_head_sha == context.head_sha &&
    context.review_run_id != "" && context.review_run_id != context.maker_run_id &&
    context.review_model != "" && context.review_model != context.maker_model
};

@id("merge-tier0-app-approval")
permit (principal, action == Action::"merge", resource)
when { context.tier0 && context.app_approved_head_sha == context.head_sha && context.review_run_id == "" };
