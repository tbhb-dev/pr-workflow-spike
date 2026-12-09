# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from wordcount import count_lines, count_words


class CountWords(unittest.TestCase):
    def test_counts(self) -> None:
        self.assertEqual(count_words("a b  c"), 3)

    def test_empty(self) -> None:
        self.assertEqual(count_words(""), 0)

    def test_punctuation_only_tokens(self) -> None:
        self.assertEqual(count_words("hello -- world"), 2)
        self.assertEqual(count_words("-- ... !?"), 0)

    def test_punctuation_inside_words(self) -> None:
        self.assertEqual(count_words("don't a1 -x-"), 3)

    def test_none(self) -> None:
        self.assertEqual(count_words(None), 0)

    def test_non_str_raises(self) -> None:
        for bad in (123, b"a b", ["a"]):
            with self.assertRaises(TypeError):
                count_words(bad)  # type: ignore[arg-type]


class CountLines(unittest.TestCase):
    def test_counts(self) -> None:
        self.assertEqual(count_lines("a\nb\nc"), 3)

    def test_empty(self) -> None:
        self.assertEqual(count_lines(""), 0)

    def test_skips_blank_lines(self) -> None:
        self.assertEqual(count_lines("a\n\n  \nb\n"), 2)


if __name__ == "__main__":
    unittest.main()
