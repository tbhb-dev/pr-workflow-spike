# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from wordcount import count_words


class CountWords(unittest.TestCase):
    def test_counts(self) -> None:
        self.assertEqual(count_words("a b  c"), 3)

    def test_empty(self) -> None:
        self.assertEqual(count_words(""), 0)

    def test_none(self) -> None:
        self.assertEqual(count_words(None), 0)

    def test_non_str(self) -> None:
        for value in (1, b"a b", ["a"]):
            with self.assertRaisesRegex(TypeError, "text must be str or None"):
                count_words(value)  # type: ignore[arg-type]


if __name__ == "__main__":
    unittest.main()
