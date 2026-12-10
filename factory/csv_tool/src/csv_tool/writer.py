# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Write rows as CSV, quoting only when needed."""

from collections.abc import Iterable, Sequence


def format_field(value: str, delimiter: str = ",") -> str:
    """Quote value only if it holds the delimiter, a quote or a line break."""
    if any(c in value for c in (delimiter, '"', "\n", "\r")):
        return '"' + value.replace('"', '""') + '"'
    return value


def write_csv(header: Sequence[str], rows: Iterable[Sequence[str]], delimiter: str = ",") -> str:
    """Return header and rows as CSV text, one \n-terminated line per record.

    An empty single-field record is written as "" so it is not a blank line.

    Raises ValueError if delimiter is not one character other than a quote, CR or LF.
    """
    if len(delimiter) != 1 or delimiter in '"\r\n':
        raise ValueError(f"invalid delimiter: {delimiter!r}")
    lines = []
    for record in [header, *rows]:
        if len(record) == 1 and record[0] == "":
            lines.append('""')
        else:
            lines.append(delimiter.join(format_field(v, delimiter) for v in record))
    return "\n".join(lines) + "\n"
