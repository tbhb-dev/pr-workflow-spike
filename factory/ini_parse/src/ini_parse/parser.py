# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""The INI parser.

Grammar: `[name]` headers, `key = value` entries, whole-line comments
starting with `;` or `#`, and indented lines that continue the previous
value (joined with a newline). A value wrapped in matching single or double
quotes is unquoted. Keys before the first header go in a default section whose
name is None. Inline comments are not recognised.
"""

from dataclasses import dataclass, field

COMMENT_CHARS = ";#"


class ParseError(ValueError):
    """A malformed line. The message names the line number."""

    def __init__(self, line: int, message: str) -> None:
        super().__init__(f"line {line}: {message}")
        self.line = line
        self.message = message


@dataclass
class Entry:
    key: str
    value: str
    line: int
    quoted: bool = False


@dataclass
class Section:
    name: str | None
    line: int
    entries: list[Entry] = field(default_factory=list)


@dataclass
class Document:
    sections: list[Section] = field(default_factory=list)

    def get(self, name: str | None) -> Section | None:
        """Return the first section called name, or None."""
        return next((s for s in self.sections if s.name == name), None)


def _unquote(raw: str, line: int) -> tuple[str, bool]:
    if not raw or raw[0] not in "\"'":
        return raw, False
    quote = raw[0]
    end = raw.find(quote, 1)
    if end == -1:
        raise ParseError(line, "unterminated quoted value")
    if end != len(raw) - 1:
        raise ParseError(line, "text after closing quote")
    return raw[1:end], True


def parse(text: str) -> Document:
    """Parse text into a Document, or raise ParseError."""
    doc = Document()
    section: Section | None = None
    # The entry being built: (entry, raw value pieces).
    current: tuple[Entry, list[str]] | None = None

    def finish() -> None:
        nonlocal current
        if current is not None:
            entry, pieces = current
            entry.value, entry.quoted = _unquote("\n".join(pieces).strip(), entry.line)
            current = None

    for number, line in enumerate(text.splitlines(), start=1):
        stripped = line.strip()
        if not stripped:
            finish()
            continue
        if stripped[0] in COMMENT_CHARS:
            continue
        if line[0].isspace() and current is not None:
            current[1].append(stripped)
            continue
        finish()
        if stripped[0] == "[":
            if not stripped.endswith("]"):
                raise ParseError(number, "unterminated section header")
            name = stripped[1:-1].strip()
            if not name:
                raise ParseError(number, "empty section name")
            section = Section(name, number)
            doc.sections.append(section)
            continue
        key, sep, rest = stripped.partition("=")
        key = key.strip()
        if not sep:
            raise ParseError(number, "expected 'key = value'")
        if not key:
            raise ParseError(number, "empty key")
        if section is None:
            section = Section(None, number)
            doc.sections.append(section)
        entry = Entry(key, "", number)
        section.entries.append(entry)
        current = (entry, [rest.strip()])
    finish()
    return doc
