# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from ini_fmt import format_text
from ini_parse import ParseError, parse


class Spacing(unittest.TestCase):
    def test_normalises_around_equals(self) -> None:
        self.assertEqual(format_text("[s]\n c\t=\t3  \na=1\nb   =   2\n"), "[s]\nc = 3\na = 1\nb = 2\n")

    def test_empty_value(self) -> None:
        self.assertEqual(format_text("[s]\nk=\nj =   \n"), "[s]\nk =\nj =\n")

    def test_value_with_equals_and_inner_spaces(self) -> None:
        self.assertEqual(format_text("[s]\nu=a = b  c\n"), "[s]\nu = a = b  c\n")

    def test_quotes_kept(self) -> None:
        self.assertEqual(format_text("[s]\nk=\"  x \"\n"), "[s]\nk = \"  x \"\n")

    def test_header_trimmed(self) -> None:
        self.assertEqual(format_text("  [s]  \n"), "[s]\n")

    def test_default_section(self) -> None:
        self.assertEqual(format_text("a=1\n[s]\n"), "a = 1\n[s]\n")


class Preservation(unittest.TestCase):
    def test_comments_and_blank_lines_kept(self) -> None:
        text = "; top\n\n# two\n[s]\n  ; indented\nk = v\n\n\n[t]\n"
        self.assertEqual(format_text(text), text)

    def test_trailing_space_on_comment_removed(self) -> None:
        self.assertEqual(format_text("; hi   \n"), "; hi\n")

    def test_continuation_kept(self) -> None:
        self.assertEqual(format_text("[s]\nk=a\n    b\n    c\nj=1\n"), "[s]\nk = a\n    b\n    c\nj = 1\n")

    def test_order_kept(self) -> None:
        text = "[b]\nz = 1\ny = 2\n[a]\nx = 3\n"
        self.assertEqual(format_text(text), text)

    def test_missing_final_newline_added(self) -> None:
        self.assertEqual(format_text("[s]\nk=1"), "[s]\nk = 1\n")

    def test_empty(self) -> None:
        self.assertEqual(format_text(""), "")


class Properties(unittest.TestCase):
    def test_idempotent(self) -> None:
        text = "x=1\n;c\n[ s ]\n k =  v\n   more\n\n[t]\nq=\n"
        once = format_text(text)
        self.assertEqual(format_text(once), once)

    def test_parse_result_unchanged(self) -> None:
        text = "x=1\n[s]\n k =  v w\n   more\nj=\n"

        def shape(t: str) -> list:
            return [(s.name, [(e.key, e.value) for e in s.entries]) for s in parse(t).sections]

        self.assertEqual(shape(format_text(text)), shape(text))

    def test_indented_bracket_continuation_kept(self) -> None:
        text = "[s]\nk = a\n  [x]\n"
        self.assertEqual(format_text(text), text)
        self.assertEqual(parse(format_text(text)).sections[0].entries[0].value, "a\n[x]")

    def test_parse_error_propagates(self) -> None:
        with self.assertRaises(ParseError) as ctx:
            format_text("[s]\nk=1\nbad\n")
        self.assertEqual(ctx.exception.line, 3)


if __name__ == "__main__":
    unittest.main()
