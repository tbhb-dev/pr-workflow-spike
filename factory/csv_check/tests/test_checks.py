# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from csv_check import (
    Finding,
    check_all,
    check_duplicate_headers,
    check_ragged,
    check_required,
    check_types,
)
from csv_read import read_csv


class Ragged(unittest.TestCase):
    def test_clean(self) -> None:
        self.assertEqual(check_ragged(read_csv("a,b\n1,2\n")), [])

    def test_short_and_long(self) -> None:
        t = read_csv("a,b\n1\n1,2\n1,2,3\n")
        self.assertEqual(
            check_ragged(t),
            [
                Finding(2, "ragged-row", "expected 2 fields, found 1"),
                Finding(4, "ragged-row", "expected 2 fields, found 3"),
            ],
        )

    def test_uses_source_line(self) -> None:
        t = read_csv("a,b\n\n\n1\n")
        self.assertEqual([f.row for f in check_ragged(t)], [4])


class DuplicateHeaders(unittest.TestCase):
    def test_clean(self) -> None:
        self.assertEqual(check_duplicate_headers(read_csv("a,b\n")), [])

    def test_duplicate(self) -> None:
        got = check_duplicate_headers(read_csv("a,b,a\n1,2,3\n"))
        self.assertEqual([(f.row, f.rule) for f in got], [(1, "duplicate-header")])
        self.assertIn("'a'", got[0].message)

    def test_triple_reports_twice(self) -> None:
        self.assertEqual(len(check_duplicate_headers(read_csv("a,a,a\n"))), 2)

    def test_case_sensitive(self) -> None:
        self.assertEqual(check_duplicate_headers(read_csv("a,A\n")), [])


class Required(unittest.TestCase):
    def test_empty_value(self) -> None:
        t = read_csv("a,b\n1,\n,2\n")
        got = check_required(t, ["a", "b"])
        self.assertEqual([(f.row, f.rule) for f in got], [(2, "empty-required"), (3, "empty-required")])

    def test_blank_counts_as_empty(self) -> None:
        self.assertEqual(len(check_required(read_csv("a\n   \n"), ["a"])), 1)

    def test_optional_column_ignored(self) -> None:
        self.assertEqual(check_required(read_csv("a,b\n1,\n"), ["a"]), [])

    def test_missing_column(self) -> None:
        got = check_required(read_csv("a\n1\n"), ["z"])
        self.assertEqual([(f.row, f.rule) for f in got], [(1, "missing-column")])

    def test_short_row_skipped(self) -> None:
        self.assertEqual(check_required(read_csv("a,b\n1\n"), ["b"]), [])

    def test_none_required(self) -> None:
        self.assertEqual(check_required(read_csv("a\n\n"), []), [])


class Types(unittest.TestCase):
    def test_valid_values(self) -> None:
        t = read_csv("i,f,d\n-3,1.5,2024-02-29\n7,1e3,1999-12-31\n")
        self.assertEqual(check_types(t, {"i": "int", "f": "float", "d": "date"}), [])

    def test_bad_int(self) -> None:
        t = read_csv("n\n1\n1.5\nx\n")
        got = check_types(t, {"n": "int"})
        self.assertEqual([(f.row, f.rule) for f in got], [(3, "bad-type"), (4, "bad-type")])

    def test_bad_float(self) -> None:
        got = check_types(read_csv("n\nabc\n2.5\n"), {"n": "float"})
        self.assertEqual([f.row for f in got], [2])

    def test_bad_date(self) -> None:
        t = read_csv("d\n2024-13-01\n2023-02-29\n20240101\n01/02/2024\n2024-01-31\n")
        got = check_types(t, {"d": "date"})
        self.assertEqual([f.row for f in got], [2, 3, 4, 5])

    def test_empty_is_not_a_type_error(self) -> None:
        self.assertEqual(check_types(read_csv("n,m\n,1\n"), {"n": "int"}), [])

    def test_surrounding_space_is_tolerated(self) -> None:
        self.assertEqual(check_types(read_csv("n\n 4 \n"), {"n": "int"}), [])

    def test_missing_column(self) -> None:
        got = check_types(read_csv("a\n1\n"), {"z": "int"})
        self.assertEqual([f.rule for f in got], ["missing-column"])

    def test_unknown_type(self) -> None:
        with self.assertRaises(ValueError):
            check_types(read_csv("a\n1\n"), {"a": "bool"})

    def test_short_row_skipped(self) -> None:
        self.assertEqual(check_types(read_csv("a,b\n1\n"), {"b": "int"}), [])


class All(unittest.TestCase):
    def test_sorted_by_row(self) -> None:
        t = read_csv("a,b,a\n1,x,3\n,2\n")
        got = check_all(t, required=["a"], types={"b": "int"})
        self.assertEqual(
            [(f.row, f.rule) for f in got],
            [(1, "duplicate-header"), (2, "bad-type"), (3, "ragged-row"), (3, "empty-required")],
        )

    def test_clean(self) -> None:
        self.assertEqual(check_all(read_csv("a,b\n1,2\n"), ["a"], {"b": "int"}), [])

    def test_str(self) -> None:
        self.assertEqual(str(Finding(3, "r", "m")), "row 3: r: m")


if __name__ == "__main__":
    unittest.main()
