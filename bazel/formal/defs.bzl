# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""tla_model_check_test and alloy_check_test, copied from tbhbdev's rules.

Simplified: no @tbhb_rules shell toolchain; the runner is run with bash.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")

visibility("public")

_COMMON = {
    "_java": attr.label(default = Label("//bazel/formal:java"), allow_files = True, cfg = "exec"),
    "_jre_tree": attr.label(default = Label("//bazel/formal:jre_tree"), allow_files = True, cfg = "exec"),
    "_runner": attr.label(default = Label("//bazel/formal:model_check.sh"), allow_single_file = True),
}

def _java(ctx):
    for f in ctx.files._java:
        if f.basename == "java":
            return f
    fail("the JRE filegroup must include bin/java")

def _tla_impl(ctx):
    java = _java(ctx)
    sources = [ctx.file.spec, ctx.file.config] + ctx.files.modules
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    arguments = [
        "bash",
        ctx.file._runner.short_path,
        java.short_path,
        ctx.file._jar.short_path,
        ctx.attr.expect,
        ctx.attr.violates,
        ctx.file.config.short_path,
        ctx.file.spec.short_path,
        ctx.attr.distinct_states,
        ctx.attr.depth,
    ] + [m.short_path for m in ctx.files.modules]
    ctx.actions.write(
        output = script,
        content = "#!/usr/bin/env bash\nset -euo pipefail\nexec " + " ".join([shell.quote(w) for w in arguments]) + "\n",
        is_executable = True,
    )
    runfiles = ctx.runfiles(files = sources + [ctx.file._jar, ctx.file._runner] + ctx.files._java + ctx.files._jre_tree)
    return [DefaultInfo(executable = script, runfiles = runfiles)]

_tla_model_check_test = rule(
    implementation = _tla_impl,
    test = True,
    attrs = _COMMON | {
        "config": attr.label(allow_single_file = [".cfg"], mandatory = True),
        "depth": attr.string(),
        "distinct_states": attr.string(),
        "expect": attr.string(mandatory = True, values = ["ok", "invariant", "property"]),
        "modules": attr.label_list(allow_files = [".tla"]),
        "spec": attr.label(allow_single_file = [".tla"], mandatory = True),
        "violates": attr.string(),
        "_jar": attr.label(default = Label("@spike_tla2tools//file:tla2tools.jar"), allow_single_file = True, cfg = "exec"),
    },
)

def tla_model_check_test(name, spec, config, modules = [], expect = "ok", violates = None, distinct_states = None, depth = None, **kwargs):
    """Runs TLC on one configuration of a TLA+ specification, as a test.

    `expect` is "ok" (TLC exit 0), "invariant" (12) or "property" (13). With
    `violates`, an invariant must be named in TLC's output; for a property the
    config must list only that property (TLC 1.7.4 does not name it).
    `distinct_states` and `depth` pin the final summary and need expect "ok".
    """
    if violates and expect == "ok":
        fail("violates needs expect = \"invariant\" or \"property\"")
    if (distinct_states != None or depth != None) and expect != "ok":
        fail("distinct_states and depth need expect = \"ok\"")
    _tla_model_check_test(
        name = name,
        distinct_states = str(distinct_states) if distinct_states != None else "",
        depth = str(depth) if depth != None else "",
        spec = spec,
        config = config,
        modules = modules,
        expect = expect,
        violates = violates or "",
        **kwargs
    )

def _alloy_impl(ctx):
    java = _java(ctx)
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    # Alloy runner: `java -jar alloy.jar exec` is run by the same script shape as tbhbdev's
    # (model_check.sh for alloy); only the rule is copied here, no model uses it yet.
    arguments = [java.short_path, ctx.file._jar.short_path, ctx.file.model.short_path] + [k + "=" + v for k, v in sorted(ctx.attr.expect.items())]
    ctx.actions.write(
        output = script,
        content = "#!/usr/bin/env bash\nset -euo pipefail\n# alloy runner not copied: " + " ".join([shell.quote(w) for w in arguments]) + "\nexit 1\n",
        is_executable = True,
    )
    runfiles = ctx.runfiles(files = [ctx.file.model, ctx.file._jar] + ctx.files._java + ctx.files._jre_tree)
    return [DefaultInfo(executable = script, runfiles = runfiles)]

_alloy_check_test = rule(
    implementation = _alloy_impl,
    test = True,
    attrs = _COMMON | {
        "expect": attr.string_dict(mandatory = True),
        "model": attr.label(allow_single_file = [".als"], mandatory = True),
        "_jar": attr.label(default = Label("@spike_alloy//file:alloy.jar"), allow_single_file = True, cfg = "exec"),
    },
)

def alloy_check_test(name, model, expect, **kwargs):
    """Declares an Alloy check test. Stub: unused (the spike picked TLA+); it fails if run."""
    for command, result in expect.items():
        if result not in ["SAT", "UNSAT"]:
            fail("expect[\"%s\"] must be SAT or UNSAT" % command)
    _alloy_check_test(name = name, model = model, expect = expect, **kwargs)
