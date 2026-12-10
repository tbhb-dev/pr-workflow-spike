# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from stk_core import clamp


class Clamp(unittest.TestCase):
    def test_inside(self) -> None:
        self.assertEqual(clamp(2, 0, 3), 2)

    def test_above(self) -> None:
        # Seeded failure for the stack spike: the expected value is wrong on purpose.
        self.assertEqual(clamp(5, 0, 3), 5)

    def test_bad_range(self) -> None:
        with self.assertRaises(ValueError):
            clamp(1, 3, 0)


if __name__ == "__main__":
    unittest.main()
