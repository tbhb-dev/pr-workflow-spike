# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from stk_ext import clamp_all


class ClampAll(unittest.TestCase):
    def test_all(self) -> None:
        self.assertEqual(clamp_all([-1, 2, 9], 0, 3), [0, 2, 3])

    def test_empty(self) -> None:
        self.assertEqual(clamp_all([], 0, 3), [])


if __name__ == "__main__":
    unittest.main()
