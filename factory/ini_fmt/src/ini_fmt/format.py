# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""The formatter."""

from ini_parse import parse


def format_text(text: str) -> str:
    """Return text with `key = value` spacing normalised.

    Comments, blank lines, continuation lines, headers and order are kept.
    Line endings are normalised to LF.
    Header and entry lines lose their indentation and trailing space; an entry
    with no value is written `key =`. Raises ini_parse.ParseError on bad input.
    """
    sections = parse(text).sections
    entry_lines = {e.line for s in sections for e in s.entries}
    header_lines = {s.line for s in sections if s.name is not None}
    out = []
    for number, line in enumerate(text.splitlines(), start=1):
        if number in entry_lines:
            key, _, value = line.partition("=")
            line = f"{key.strip()} = {value.strip()}".rstrip()
        elif number in header_lines:
            line = line.strip()
        else:
            line = line.rstrip()
        out.append(line)
    return "\n".join(out) + "\n" if out else ""
