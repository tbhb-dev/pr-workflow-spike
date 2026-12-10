# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Command line: format or lint one INI file."""

import sys
from collections.abc import Sequence

from ini_fmt.format import format_text
from ini_lint import lint
from ini_parse import ParseError, parse

USAGE = "usage: ini_fmt [--lint] FILE"


def main(argv: Sequence[str] | None = None) -> int:
    """Print the formatted file, or with --lint print findings.

    Returns 0 on success, 1 if lint found anything, 2 on bad usage, an
    unreadable file or a parse error.
    """
    args = list(sys.argv[1:] if argv is None else argv)
    do_lint = "--lint" in args
    paths = [a for a in args if a != "--lint"]
    if len(paths) != 1:
        print(USAGE, file=sys.stderr)
        return 2
    try:
        with open(paths[0], encoding="utf-8") as f:
            text = f.read()
        if do_lint:
            findings = lint(parse(text))
            for finding in findings:
                print(finding)
            return 1 if findings else 0
        sys.stdout.write(format_text(text))
    except OSError as err:
        print(f"ini_fmt: {err}", file=sys.stderr)
        return 2
    except ParseError as err:
        print(f"ini_fmt: {paths[0]}: {err}", file=sys.stderr)
        return 2
    return 0
