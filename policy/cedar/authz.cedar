// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

@id("authz-report-verdict")
permit (principal, action == Action::"report_verdict", resource)
when {
    principal.kind == "review" && principal.pr > 0 && principal.pr == resource.pr &&
    principal.head_sha != "" && principal.head_sha == resource.head_sha
};

@id("authz-push")
permit (principal, action == Action::"push", resource)
when {
    (principal.kind == "build" || principal.kind == "fix") &&
    resource.branch like "agent/*" && principal.branch == resource.branch
};

@id("authz-push-no-dotdot")
forbid (principal, action == Action::"push", resource)
when { resource.branch like "*..*" };

@id("authz-read-review")
permit (principal, action == Action::"read_review", resource)
when { principal.kind == "fix" && principal.pr > 0 && principal.pr == resource.pr };
