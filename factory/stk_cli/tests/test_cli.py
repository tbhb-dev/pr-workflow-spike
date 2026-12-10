# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import unittest

from stk_cli import main


class Main(unittest.TestCase):
    def test_main(self) -> None:
        self.assertEqual(main(["-1", "4", "12"]), "0 4 10")


if __name__ == "__main__":
    unittest.main()
