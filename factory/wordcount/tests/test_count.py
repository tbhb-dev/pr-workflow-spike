# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from wordcount import count_words


class CountWords(unittest.TestCase):
    def test_counts(self) -> None:
        self.assertEqual(count_words("a b  c"), 3)

    def test_empty(self) -> None:
        self.assertEqual(count_words(""), 0)


if __name__ == "__main__":
    unittest.main()
