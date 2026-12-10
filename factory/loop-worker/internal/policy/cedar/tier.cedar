// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Per-path facts. Cedar has no quantifiers, so the engine asks once per path and aggregates.
@id("tier-path-doc")
permit (principal, action == Action::"path_doc", resource)
when {
    (resource.path like "docs/*" || (resource.path like "*.md" && !(resource.path like "*/*"))) &&
    !(resource.path like "*..*")
};

@id("tier-never-policy-dir")
permit (principal, action == Action::"path_never", resource)
when { resource.path like "policy/*" || resource.path like "*/policy/*" };

@id("tier-never-policy-files")
permit (principal, action == Action::"path_never", resource)
when { resource.path like "*.cedar" || resource.path like "*.cedarschema" || resource.path like "*.rego" };

@id("tier-never-github")
permit (principal, action == Action::"path_never", resource)
when { resource.path like ".github/*" };

@id("tier-never-factory-go")
permit (principal, action == Action::"path_never", resource)
when { resource.path like "factory/*" && resource.path like "*.go" };

@id("tier-never-build-pins")
permit (principal, action == Action::"path_never", resource)
when {
    resource.path like "MODULE.bazel*" || resource.path like "*/MODULE.bazel*" ||
    resource.path == "go.mod" || resource.path == "go.sum" ||
    resource.path like "*/go.mod" || resource.path like "*/go.sum"
};

@id("tier-never-deploy")
permit (principal, action == Action::"path_never", resource)
when { resource.path like "deploy/*" };

// Tier 0: the auto-reviews App may approve alone.
@id("tier-0")
permit (principal, action == Action::"tier0", resource)
when {
    context.path_count > 0 && context.all_doc_paths && context.lines <= 40 && !context.needs_model_review
};

@id("tier-never-0")
forbid (principal, action == Action::"tier0", resource)
when { context.any_never_paths };
