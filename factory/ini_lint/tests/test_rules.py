# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from ini_lint import (
    RULES,
    Finding,
    case_collisions,
    duplicate_keys,
    duplicate_sections,
    empty_sections,
    empty_values,
    lint,
)
from ini_parse import parse


def pairs(findings: list[Finding]) -> list[tuple[int, str]]:
    return [(f.line, f.rule) for f in findings]


class DuplicateSections(unittest.TestCase):
    def test_clean(self) -> None:
        self.assertEqual(duplicate_sections(parse("[a]\nx=1\n[b]\ny=1\n")), [])

    def test_repeat_flagged_at_second(self) -> None:
        found = duplicate_sections(parse("[a]\nx=1\n[b]\ny=1\n[a]\nz=1\n"))
        self.assertEqual(pairs(found), [(5, "duplicate-section")])
        self.assertIn("line 1", found[0].message)

    def test_third_repeat_points_at_first(self) -> None:
        found = duplicate_sections(parse("[a]\n[a]\n[a]\n"))
        self.assertEqual([f.line for f in found], [2, 3])
        self.assertIn("line 1", found[1].message)

    def test_names_are_case_sensitive(self) -> None:
        self.assertEqual(duplicate_sections(parse("[a]\n[A]\n")), [])


class DuplicateKeys(unittest.TestCase):
    def test_clean(self) -> None:
        self.assertEqual(duplicate_keys(parse("[a]\nx=1\ny=2\n")), [])

    def test_repeat_in_section(self) -> None:
        found = duplicate_keys(parse("[a]\nx=1\ny=2\nx=3\n"))
        self.assertEqual(pairs(found), [(4, "duplicate-key")])
        self.assertIn("line 2", found[0].message)

    def test_same_key_in_other_section_ok(self) -> None:
        self.assertEqual(duplicate_keys(parse("[a]\nx=1\n[b]\nx=1\n")), [])

    def test_default_section(self) -> None:
        found = duplicate_keys(parse("x=1\nx=2\n[a]\nx=3\n"))
        self.assertEqual(pairs(found), [(2, "duplicate-key")])

    def test_case_differences_are_not_duplicates(self) -> None:
        self.assertEqual(duplicate_keys(parse("[a]\nx=1\nX=2\n")), [])


class EmptyValues(unittest.TestCase):
    def test_flagged(self) -> None:
        found = empty_values(parse("[a]\nx =\ny = 1\nz=\n"))
        self.assertEqual(pairs(found), [(2, "empty-value"), (4, "empty-value")])

    def test_quoted_empty_allowed(self) -> None:
        self.assertEqual(empty_values(parse("[a]\nx = \"\"\n")), [])

    def test_continuation_fills_value(self) -> None:
        self.assertEqual(empty_values(parse("[a]\nx =\n  filled\n")), [])


class CaseCollisions(unittest.TestCase):
    def test_flagged_at_later_spelling(self) -> None:
        found = case_collisions(parse("[a]\nName=1\nNAME=2\n"))
        self.assertEqual(pairs(found), [(3, "case-collision")])
        self.assertIn("'Name'", found[0].message)

    def test_exact_duplicates_left_to_duplicate_keys(self) -> None:
        self.assertEqual(case_collisions(parse("[a]\nx=1\nx=2\n")), [])

    def test_three_spellings(self) -> None:
        found = case_collisions(parse("[a]\nk=1\nK=2\nk=3\nKk=4\n"))
        self.assertEqual([f.line for f in found], [3])

    def test_other_section_ok(self) -> None:
        self.assertEqual(case_collisions(parse("[a]\nk=1\n[b]\nK=1\n")), [])


class EmptySections(unittest.TestCase):
    def test_flagged(self) -> None:
        found = empty_sections(parse("[a]\n; nothing\n[b]\nx=1\n[c]\n"))
        self.assertEqual(pairs(found), [(1, "empty-section"), (5, "empty-section")])

    def test_default_section_never_empty(self) -> None:
        self.assertEqual(empty_sections(parse("x=1\n")), [])


class LintAll(unittest.TestCase):
    def test_clean_document(self) -> None:
        self.assertEqual(lint(parse("[a]\nx=1\n[b]\ny=2\n")), [])

    def test_sorted_by_line(self) -> None:
        doc = parse("[a]\nx=\n[b]\n[a]\ny=1\ny=2\nY=3\n")
        self.assertEqual(
            pairs(lint(doc)),
            [
                (2, "empty-value"),
                (3, "empty-section"),
                (4, "duplicate-section"),
                (6, "duplicate-key"),
                (7, "case-collision"),
            ],
        )

    def test_custom_rules(self) -> None:
        doc = parse("[a]\nx=\n[b]\n")
        self.assertEqual(pairs(lint(doc, (empty_sections,))), [(3, "empty-section")])

    def test_all_rules_registered(self) -> None:
        self.assertEqual(len(RULES), 5)

    def test_finding_str(self) -> None:
        self.assertEqual(str(Finding(3, "r", "m")), "line 3: r: m")


if __name__ == "__main__":
    unittest.main()
