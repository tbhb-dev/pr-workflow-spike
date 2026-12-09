<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Factory

## slug

`factory/slug` is a Go package that turns titles into URL-safe slugs: `Make` lowercases its input and joins the letters and digits with single hyphens. Run its tests with `bazel test //factory/slug:slug_test`.

## wordcount

`factory/wordcount` is a Python package whose `count_words` returns the number of whitespace-separated words in a string, ignoring tokens with no letter or digit. Run its tests with `bazel test //factory/wordcount:test_count`.
