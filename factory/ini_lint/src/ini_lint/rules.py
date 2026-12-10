# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Lint rules. Each rule takes a Document and returns a list of Findings."""

from collections.abc import Callable
from dataclasses import dataclass

from ini_parse import Document


@dataclass(frozen=True)
class Finding:
    line: int
    rule: str
    message: str

    def __str__(self) -> str:
        return f"line {self.line}: {self.rule}: {self.message}"


def duplicate_sections(doc: Document) -> list[Finding]:
    """Flag each repeat of a section name, at the repeat's line."""
    seen: dict[str | None, int] = {}
    out = []
    for section in doc.sections:
        if section.name in seen:
            out.append(
                Finding(
                    section.line,
                    "duplicate-section",
                    f"section [{section.name}] already defined at line {seen[section.name]}",
                )
            )
        else:
            seen[section.name] = section.line
    return out


def duplicate_keys(doc: Document) -> list[Finding]:
    """Flag each repeat of an identical key within one section."""
    out = []
    for section in doc.sections:
        seen: dict[str, int] = {}
        for entry in section.entries:
            if entry.key in seen:
                out.append(
                    Finding(
                        entry.line,
                        "duplicate-key",
                        f"key '{entry.key}' already defined at line {seen[entry.key]}",
                    )
                )
            else:
                seen[entry.key] = entry.line
    return out


def empty_values(doc: Document) -> list[Finding]:
    """Flag keys with an empty value. An explicit empty string \"\" is allowed."""
    return [
        Finding(entry.line, "empty-value", f"key '{entry.key}' has an empty value")
        for section in doc.sections
        for entry in section.entries
        if entry.value == "" and not entry.quoted
    ]


def case_collisions(doc: Document) -> list[Finding]:
    """Flag a key spelled differently from an earlier key that differs only by case."""
    out = []
    for section in doc.sections:
        spellings: dict[str, tuple[str, int]] = {}
        for entry in section.entries:
            folded = entry.key.casefold()
            first = spellings.setdefault(folded, (entry.key, entry.line))
            if first[0] != entry.key:
                out.append(
                    Finding(
                        entry.line,
                        "case-collision",
                        f"key '{entry.key}' differs only by case from '{first[0]}' at line {first[1]}",
                    )
                )
    return out


def empty_sections(doc: Document) -> list[Finding]:
    """Flag sections that have no keys."""
    return [
        Finding(section.line, "empty-section", f"section [{section.name}] has no keys")
        for section in doc.sections
        if not section.entries
    ]


Rule = Callable[[Document], list[Finding]]

RULES: tuple[Rule, ...] = (
    duplicate_sections,
    duplicate_keys,
    empty_values,
    case_collisions,
    empty_sections,
)


def lint(doc: Document, rules: tuple[Rule, ...] = RULES) -> list[Finding]:
    """Run rules over doc; findings come back sorted by line."""
    findings = [f for rule in rules for f in rule(doc)]
    return sorted(findings, key=lambda f: (f.line, f.rule))
