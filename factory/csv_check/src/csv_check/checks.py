# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Each check takes a Table and returns a list of findings.

A finding's row is the source line the offending row starts on.
"""

from collections.abc import Callable, Collection, Mapping
from dataclasses import dataclass
from datetime import date

from csv_read import Table


@dataclass(frozen=True)
class Finding:
    row: int
    rule: str
    message: str

    def __str__(self) -> str:
        return f"row {self.row}: {self.rule}: {self.message}"


def _is_date(value: str) -> None:
    date.fromisoformat(value)
    if len(value) != 10:  # reject forms like 20240101
        raise ValueError(value)


TYPES: dict[str, Callable[[str], object]] = {
    "int": int,
    "float": float,
    "date": _is_date,
}


def check_ragged(table: Table) -> list[Finding]:
    """Rows whose field count differs from the header's."""
    want = len(table.header)
    return [
        Finding(line, "ragged-row", f"expected {want} fields, found {len(row)}")
        for row, line in zip(table.rows, table.lines)
        if len(row) != want
    ]


def check_duplicate_headers(table: Table) -> list[Finding]:
    """One finding per repeated header name, after its first use."""
    seen: set[str] = set()
    out: list[Finding] = []
    for name in table.header:
        if name in seen:
            out.append(Finding(table.header_line, "duplicate-header", f"duplicate column {name!r}"))
        seen.add(name)
    return out


def check_required(table: Table, required: Collection[str]) -> list[Finding]:
    """Empty (or blank) values in required columns.

    A required column missing from the header is reported on the header line.
    Short rows are skipped here; check_ragged reports them.
    """
    out: list[Finding] = []
    index: dict[str, int] = {}
    for name in required:
        if name in table.header:
            index[name] = table.header.index(name)
        else:
            out.append(Finding(table.header_line, "missing-column", f"no column {name!r}"))
    for row, line in zip(table.rows, table.lines):
        for name, i in index.items():
            if i < len(row) and not row[i].strip():
                out.append(Finding(line, "empty-required", f"column {name!r} is empty"))
    return out


def check_types(table: Table, types: Mapping[str, str]) -> list[Finding]:
    """Values that do not parse as their column's declared type.

    Empty values are not type errors; use check_required for those.
    Unknown type names raise ValueError.
    """
    for kind in types.values():
        if kind not in TYPES:
            raise ValueError(f"unknown type {kind!r}; expected one of {sorted(TYPES)}")
    out: list[Finding] = []
    index: dict[str, int] = {}
    for name in types:
        if name in table.header:
            index[name] = table.header.index(name)
        else:
            out.append(Finding(table.header_line, "missing-column", f"no column {name!r}"))
    for row, line in zip(table.rows, table.lines):
        for name, i in index.items():
            if i >= len(row) or not row[i].strip():
                continue
            try:
                TYPES[types[name]](row[i].strip())
            except ValueError:
                out.append(
                    Finding(line, "bad-type", f"column {name!r}: {row[i]!r} is not {types[name]}")
                )
    return out


def check_all(
    table: Table,
    required: Collection[str] = (),
    types: Mapping[str, str] | None = None,
) -> list[Finding]:
    """Run every check and return findings ordered by row."""
    found = check_duplicate_headers(table) + check_ragged(table)
    found += check_required(table, required)
    found += check_types(table, types or {})
    return sorted(found, key=lambda f: f.row)
