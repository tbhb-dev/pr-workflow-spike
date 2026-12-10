# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Command line: check or reformat a CSV file."""

import argparse
import sys
from collections.abc import Sequence

from csv_check import check_all
from csv_read import CsvError, read_csv
from csv_tool.writer import write_csv


def _parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(prog="csv_tool")
    sub = p.add_subparsers(dest="command", required=True)
    check = sub.add_parser("check", help="report findings; exit 1 if any")
    check.add_argument("file")
    check.add_argument("--delimiter", default=",")
    check.add_argument("--required", default="", help="comma-separated column names")
    check.add_argument("--type", action="append", default=[], metavar="COL=TYPE")
    fmt = sub.add_parser("reformat", help="print the file with minimal quoting")
    fmt.add_argument("file")
    fmt.add_argument("--delimiter", default=",")
    fmt.add_argument("--out-delimiter", default=None)
    return p


def _read(path: str, delimiter: str):
    with open(path, newline="", encoding="utf-8") as f:
        return read_csv(f.read(), delimiter)


def main(argv: Sequence[str] | None = None) -> int:
    """Run the tool. Returns 0 on success, 1 on findings, 2 on bad input."""
    try:
        args = _parser().parse_args(argv)
    except SystemExit as e:
        return int(e.code or 0)
    try:
        table = _read(args.file, args.delimiter)
    except (OSError, CsvError, ValueError) as e:
        print(f"csv_tool: {e}", file=sys.stderr)
        return 2
    if args.command == "reformat":
        out_delim = args.delimiter if args.out_delimiter is None else args.out_delimiter
        try:
            out = write_csv(table.header, table.rows, out_delim)
        except ValueError as e:
            print(f"csv_tool: {e}", file=sys.stderr)
            return 2
        sys.stdout.write(out)
        return 0
    types: dict[str, str] = {}
    for spec in args.type:
        col, sep, kind = spec.partition("=")
        if not sep or not col:
            print(f"csv_tool: bad --type {spec!r}; expected COL=TYPE", file=sys.stderr)
            return 2
        types[col] = kind
    required = [c for c in args.required.split(",") if c]
    try:
        findings = check_all(table, required, types)
    except ValueError as e:
        print(f"csv_tool: {e}", file=sys.stderr)
        return 2
    for finding in findings:
        print(finding)
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main())
