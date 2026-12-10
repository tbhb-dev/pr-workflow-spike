# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from ini_parse import ParseError, parse


class Basics(unittest.TestCase):
    def test_empty(self) -> None:
        self.assertEqual(parse("").sections, [])
        self.assertEqual(parse("\n  \n").sections, [])

    def test_sections_in_order(self) -> None:
        doc = parse("[b]\n[a]\n[c]\n")
        self.assertEqual([s.name for s in doc.sections], ["b", "a", "c"])

    def test_entries_and_line_numbers(self) -> None:
        doc = parse("[s]\nk = v\n\nother=2\n")
        section = doc.sections[0]
        self.assertEqual(section.line, 1)
        self.assertEqual([(e.key, e.value, e.line) for e in section.entries], [("k", "v", 2), ("other", "2", 4)])

    def test_whitespace_trimmed(self) -> None:
        doc = parse("[  s  ]\n   k   =   v w   \n")
        self.assertEqual(doc.sections[0].name, "s")
        self.assertEqual(doc.sections[0].entries[0].value, "v w")

    def test_value_may_contain_equals(self) -> None:
        self.assertEqual(parse("[s]\nurl = a=b=c\n").sections[0].entries[0].value, "a=b=c")

    def test_empty_value(self) -> None:
        entry = parse("[s]\nk =\n").sections[0].entries[0]
        self.assertEqual(entry.value, "")
        self.assertFalse(entry.quoted)

    def test_get(self) -> None:
        doc = parse("[a]\nx=1\n[b]\n")
        self.assertEqual(doc.get("a"), doc.sections[0])
        self.assertIsNone(doc.get("zzz"))

    def test_crlf(self) -> None:
        self.assertEqual(parse("[s]\r\nk = v\r\n").sections[0].entries[0].value, "v")


class DefaultSection(unittest.TestCase):
    def test_keys_before_header(self) -> None:
        doc = parse("a = 1\n[s]\nb = 2\n")
        self.assertEqual([s.name for s in doc.sections], [None, "s"])
        self.assertEqual(doc.get(None).entries[0].key, "a")
        self.assertEqual(doc.sections[0].line, 1)

    def test_no_default_when_no_keys(self) -> None:
        self.assertEqual([s.name for s in parse("; hi\n[s]\n").sections], ["s"])


class Comments(unittest.TestCase):
    def test_both_comment_styles_skipped(self) -> None:
        doc = parse("; one\n# two\n[s]\n  ; indented\nk = v\n")
        self.assertEqual(len(doc.sections[0].entries), 1)

    def test_inline_comment_is_part_of_value(self) -> None:
        self.assertEqual(parse("[s]\nk = v ; note\n").sections[0].entries[0].value, "v ; note")

    def test_comment_between_continuation_lines(self) -> None:
        doc = parse("[s]\nk = a\n  ; skip\n  b\n")
        self.assertEqual(doc.sections[0].entries[0].value, "a\nb")


class Continuation(unittest.TestCase):
    def test_continuation_joins_with_newline(self) -> None:
        doc = parse("[s]\nk = one\n  two\n\tthree\nn = 1\n")
        self.assertEqual(doc.sections[0].entries[0].value, "one\ntwo\nthree")
        self.assertEqual(doc.sections[0].entries[1].line, 5)

    def test_continuation_of_empty_value(self) -> None:
        self.assertEqual(parse("[s]\nk =\n  a\n  b\n").sections[0].entries[0].value, "a\nb")

    def test_blank_line_ends_continuation(self) -> None:
        doc = parse("[s]\nk = a\n\n  b = 2\n")
        self.assertEqual([e.key for e in doc.sections[0].entries], ["k", "b"])

    def test_indented_entry_without_previous_entry(self) -> None:
        doc = parse("[s]\n  k = v\n")
        self.assertEqual(doc.sections[0].entries[0].key, "k")

    def test_header_ends_continuation(self) -> None:
        doc = parse("[s]\nk = a\n[t]\nj = b\n")
        self.assertEqual(doc.sections[0].entries[0].value, "a")


class Quotes(unittest.TestCase):
    def test_double_and_single(self) -> None:
        entries = parse("[s]\na = \"x y\"\nb = 'z'\n").sections[0].entries
        self.assertEqual([(e.value, e.quoted) for e in entries], [("x y", True), ("z", True)])

    def test_quotes_keep_padding_and_markers(self) -> None:
        entry = parse("[s]\nk = \"  ; # = \"\n").sections[0].entries[0]
        self.assertEqual(entry.value, "  ; # = ")

    def test_empty_quoted_value(self) -> None:
        entry = parse("[s]\nk = \"\"\n").sections[0].entries[0]
        self.assertEqual((entry.value, entry.quoted), ("", True))

    def test_other_quote_inside(self) -> None:
        self.assertEqual(parse("[s]\nk = \"it's\"\n").sections[0].entries[0].value, "it's")

    def test_mid_value_quote_is_literal(self) -> None:
        entry = parse("[s]\nk = say \"hi\"\n").sections[0].entries[0]
        self.assertEqual((entry.value, entry.quoted), ('say "hi"', False))


class Errors(unittest.TestCase):
    def check(self, text: str, line: int, fragment: str) -> None:
        with self.assertRaises(ParseError) as ctx:
            parse(text)
        self.assertEqual(ctx.exception.line, line)
        self.assertIn(f"line {line}:", str(ctx.exception))
        self.assertIn(fragment, str(ctx.exception))

    def test_missing_equals(self) -> None:
        self.check("[s]\nk = v\njunk\n", 3, "key = value")

    def test_empty_key(self) -> None:
        self.check("[s]\n\n = v\n", 3, "empty key")

    def test_unterminated_header(self) -> None:
        self.check("[s\n", 1, "unterminated section")

    def test_empty_section_name(self) -> None:
        self.check("a=1\n[ ]\n", 2, "empty section")

    def test_unterminated_quote(self) -> None:
        self.check("[s]\nk = \"abc\n", 2, "unterminated quoted")

    def test_text_after_quote(self) -> None:
        self.check("[s]\nk = \"a\" b\n", 2, "after closing quote")

    def test_quote_error_names_entry_line_for_continuation(self) -> None:
        self.check("[s]\nk = \"a\n  b\n", 2, "unterminated quoted")

    def test_is_value_error(self) -> None:
        self.assertTrue(issubclass(ParseError, ValueError))


if __name__ == "__main__":
    unittest.main()
