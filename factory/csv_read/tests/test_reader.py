# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from csv_read import CsvError, read_csv


class Basics(unittest.TestCase):
    def test_header_and_rows(self) -> None:
        t = read_csv("a,b\n1,2\n3,4\n")
        self.assertEqual(t.header, ["a", "b"])
        self.assertEqual(t.rows, [["1", "2"], ["3", "4"]])
        self.assertEqual(t.lines, [2, 3])

    def test_no_trailing_newline(self) -> None:
        self.assertEqual(read_csv("a,b\n1,2").rows, [["1", "2"]])

    def test_header_only(self) -> None:
        t = read_csv("a,b\n")
        self.assertEqual(t.header, ["a", "b"])
        self.assertEqual(t.rows, [])

    def test_empty_fields(self) -> None:
        self.assertEqual(read_csv("a,b,c\n,,\n").rows, [["", "", ""]])

    def test_trailing_empty_field(self) -> None:
        self.assertEqual(read_csv("a,b\n1,").rows, [["1", ""]])

    def test_crlf(self) -> None:
        t = read_csv("a,b\r\n1,2\r\n")
        self.assertEqual(t.rows, [["1", "2"]])

    def test_ragged_rows_are_kept(self) -> None:
        t = read_csv("a,b\n1\n1,2,3\n")
        self.assertEqual(t.rows, [["1"], ["1", "2", "3"]])


class BlankLines(unittest.TestCase):
    def test_blank_lines_skipped(self) -> None:
        t = read_csv("\na,b\n\n1,2\n\n\n3,4\n")
        self.assertEqual(t.header, ["a", "b"])
        self.assertEqual(t.rows, [["1", "2"], ["3", "4"]])
        self.assertEqual(t.header_line, 2)
        self.assertEqual(t.lines, [4, 7])

    def test_quoted_empty_is_a_row(self) -> None:
        t = read_csv('a\n""\n')
        self.assertEqual(t.rows, [[""]])

    def test_empty_input(self) -> None:
        with self.assertRaises(CsvError):
            read_csv("")
        with self.assertRaises(CsvError):
            read_csv("\n\n")


class Quoting(unittest.TestCase):
    def test_embedded_comma(self) -> None:
        self.assertEqual(read_csv('a,b\n"x,y",z\n').rows, [["x,y", "z"]])

    def test_embedded_quote(self) -> None:
        self.assertEqual(read_csv('a\n"say ""hi"""\n').rows, [['say "hi"']])

    def test_embedded_newline(self) -> None:
        t = read_csv('a,b\n"x\ny",z\n3,4\n')
        self.assertEqual(t.rows, [["x\ny", "z"], ["3", "4"]])
        self.assertEqual(t.lines, [2, 4])

    def test_quoted_header(self) -> None:
        self.assertEqual(read_csv('"a,1",b\n').header, ["a,1", "b"])

    def test_spaces_are_kept(self) -> None:
        self.assertEqual(read_csv("a,b\n x , y \n").rows, [[" x ", " y "]])


class Delimiter(unittest.TestCase):
    def test_semicolon(self) -> None:
        t = read_csv("a;b\n1,5;2\n", delimiter=";")
        self.assertEqual(t.header, ["a", "b"])
        self.assertEqual(t.rows, [["1,5", "2"]])

    def test_tab(self) -> None:
        self.assertEqual(read_csv("a\tb\n1\t2\n", delimiter="\t").rows, [["1", "2"]])

    def test_quoted_delimiter(self) -> None:
        self.assertEqual(read_csv('a|b\n"x|y"|z\n', delimiter="|").rows, [["x|y", "z"]])

    def test_invalid_delimiter(self) -> None:
        for bad in ["", ",,", '"', "\n"]:
            with self.assertRaises(ValueError):
                read_csv("a\n", delimiter=bad)


class Malformed(unittest.TestCase):
    def test_unterminated_quote(self) -> None:
        with self.assertRaises(CsvError) as cm:
            read_csv('a,b\n1,2\n3,"oops\n4,5\n')
        self.assertEqual(cm.exception.line, 3)
        self.assertIn("line 3", str(cm.exception))

    def test_text_after_closing_quote(self) -> None:
        with self.assertRaises(CsvError) as cm:
            read_csv('a,b\n"x"y,2\n')
        self.assertEqual(cm.exception.line, 2)

    def test_quote_inside_unquoted_field(self) -> None:
        with self.assertRaises(CsvError) as cm:
            read_csv('a,b\n1,\n2,x"y\n')
        self.assertIn("line 3", str(cm.exception))

    def test_quote_after_closing_quote(self) -> None:
        with self.assertRaises(CsvError):
            read_csv('a\n"x""y"z\n')

    def test_error_line_after_multiline_field(self) -> None:
        with self.assertRaises(CsvError) as cm:
            read_csv('a,b\n"x\ny",1\n3,4"\n')
        self.assertEqual(cm.exception.line, 4)

    def test_is_value_error(self) -> None:
        self.assertTrue(issubclass(CsvError, ValueError))


if __name__ == "__main__":
    unittest.main()
