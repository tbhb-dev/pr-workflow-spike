<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Standards

The spike mirrors tbhbdev's `docs/standards` in one page.

- Every source file starts with the SPDX header.
- Go code is `gofmt` clean and tested with `go_test`. Python code has a `py_test`.
- Each package has one `BUILD.bazel`. A change touches the package it names and nothing else.
- A branch made by an agent starts with `agent/`. It never edits `.github/`, `tools/`, or the Bazel and mise pins. The preflight refuses it.
