# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from csv_read import read_csv
from csv_tool import format_field, write_csv


class FormatField(unittest.TestCase):
    def test_plain(self) -> None:
        self.assertEqual(format_field("abc 123"), "abc 123")

    def test_empty(self) -> None:
        self.assertEqual(format_field(""), "")

    def test_delimiter(self) -> None:
        self.assertEqual(format_field("a,b"), '"a,b"')

    def test_other_delimiter_is_plain(self) -> None:
        self.assertEqual(format_field("a,b", ";"), "a,b")
        self.assertEqual(format_field("a;b", ";"), '"a;b"')

    def test_quote_is_doubled(self) -> None:
        self.assertEqual(format_field('say "hi"'), '"say ""hi"""')

    def test_newlines(self) -> None:
        self.assertEqual(format_field("a\nb"), '"a\nb"')
        self.assertEqual(format_field("a\rb"), '"a\rb"')

    def test_edge_spaces_not_quoted(self) -> None:
        self.assertEqual(format_field(" x "), " x ")


class WriteCsv(unittest.TestCase):
    def test_basic(self) -> None:
        self.assertEqual(write_csv(["a", "b"], [["1", "2"]]), "a,b\n1,2\n")

    def test_header_only(self) -> None:
        self.assertEqual(write_csv(["a"], []), "a\n")

    def test_quotes_only_when_needed(self) -> None:
        out = write_csv(["a", "b"], [["x,y", "z"]])
        self.assertEqual(out, 'a,b\n"x,y",z\n')

    def test_delimiter(self) -> None:
        self.assertEqual(write_csv(["a", "b"], [["1;2", "3"]], ";"), 'a;b\n"1;2";3\n')

    def test_single_empty_field_row(self) -> None:
        self.assertEqual(write_csv(["a"], [[""]]), 'a\n""\n')

    def test_accepts_iterator(self) -> None:
        self.assertEqual(write_csv(["a"], (r for r in [["1"], ["2"]])), "a\n1\n2\n")


class RoundTrip(unittest.TestCase):
    def test_round_trip(self) -> None:
        header = ["name", "note"]
        rows = [["a,b", 'q"uote'], ["multi\nline", ""], ["", ""], [" sp ", "x"]]
        t = read_csv(write_csv(header, rows))
        self.assertEqual(t.header, header)
        self.assertEqual(t.rows, rows)

    def test_round_trip_delimiter(self) -> None:
        rows = [["1;2", "3"], ["4", '"']]
        t = read_csv(write_csv(["a", "b"], rows, "|"), "|")
        self.assertEqual(t.rows, rows)

    def test_round_trip_single_column(self) -> None:
        t = read_csv(write_csv(["a"], [[""], ["x"]]))
        self.assertEqual(t.rows, [[""], ["x"]])

    def test_invalid_delimiter(self) -> None:
        for bad in ('"', "ab", "", "\n", "\r"):
            with self.assertRaises(ValueError):
                write_csv(["a"], [], bad)


if __name__ == "__main__":
    unittest.main()
