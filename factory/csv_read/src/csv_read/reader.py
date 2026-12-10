# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""A small CSV parser."""

from dataclasses import dataclass, field


class CsvError(ValueError):
    """Malformed CSV input. The message names the line number."""

    def __init__(self, line: int, message: str) -> None:
        super().__init__(f"line {line}: {message}")
        self.line = line


@dataclass
class Table:
    """A header, its data rows, and the source line each row starts on."""

    header: list[str]
    rows: list[list[str]] = field(default_factory=list)
    lines: list[int] = field(default_factory=list)
    header_line: int = 1


def _parse(text: str, delimiter: str) -> list[tuple[int, list[str]]]:
    """Return (start line, fields) for every non-blank record."""
    records: list[tuple[int, list[str]]] = []
    fields: list[str] = []
    buf: list[str] = []
    line = 1
    start = 1
    in_quotes = False
    quote_line = 1
    after_quote = False  # just closed a quoted field
    was_quoted = False  # the current field began with a quote
    i = 0
    n = len(text)

    def end_field() -> None:
        nonlocal was_quoted, after_quote
        fields.append("".join(buf))
        buf.clear()
        was_quoted = False
        after_quote = False

    def end_record() -> None:
        end_field()
        # A record that is a single empty unquoted field is a blank line.
        if fields == [""] and not blank_quoted:
            fields.clear()
            return
        records.append((start, list(fields)))
        fields.clear()

    blank_quoted = False
    while i < n:
        c = text[i]
        if in_quotes:
            if c == '"':
                if text[i + 1 : i + 2] == '"':
                    buf.append('"')
                    i += 1
                else:
                    in_quotes = False
                    after_quote = True
            else:
                if c == "\n":
                    line += 1
                buf.append(c)
        elif c == "\r" and text[i + 1 : i + 2] == "\n":
            pass
        elif c == "\n":
            blank_quoted = was_quoted
            end_record()
            blank_quoted = False
            line += 1
            start = line
        elif c == delimiter:
            end_field()
        elif c == '"':
            if buf or after_quote:
                raise CsvError(line, "unexpected quote in field")
            in_quotes = True
            was_quoted = True
            quote_line = line
        elif after_quote:
            raise CsvError(line, "text after closing quote")
        else:
            buf.append(c)
        i += 1
    if in_quotes:
        raise CsvError(quote_line, "unterminated quoted field")
    if buf or fields or was_quoted:
        blank_quoted = was_quoted
        end_record()
    return records


def read_csv(text: str, delimiter: str = ",") -> Table:
    """Parse text into a Table. The first non-blank record is the header.

    Quoted fields may hold delimiters, newlines and doubled quotes.
    Blank lines are skipped. Rows are not required to match the header
    width; csv_check reports that. Empty input raises CsvError.
    """
    if len(delimiter) != 1 or delimiter in '"\r\n':
        raise ValueError(f"invalid delimiter: {delimiter!r}")
    records = _parse(text, delimiter)
    if not records:
        raise CsvError(1, "no header row")
    header_line, header = records[0]
    return Table(
        header=header,
        rows=[fields for _, fields in records[1:]],
        lines=[start for start, _ in records[1:]],
        header_line=header_line,
    )
