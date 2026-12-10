# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import contextlib
import io
import os
import tempfile
import unittest

from csv_tool import main


class Cli(unittest.TestCase):
    def setUp(self) -> None:
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)

    def write(self, text: str) -> str:
        path = os.path.join(self.dir.name, "in.csv")
        with open(path, "w", encoding="utf-8", newline="") as f:
            f.write(text)
        return path

    def run_main(self, *argv: str) -> tuple[int, str, str]:
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = main(list(argv))
        return code, out.getvalue(), err.getvalue()


class Check(Cli):
    def test_clean(self) -> None:
        code, out, _ = self.run_main("check", self.write("a,b\n1,2\n"))
        self.assertEqual((code, out), (0, ""))

    def test_findings(self) -> None:
        path = self.write("a,b\n1\n")
        code, out, _ = self.run_main("check", path)
        self.assertEqual(code, 1)
        self.assertEqual(out, "row 2: ragged-row: expected 2 fields, found 1\n")

    def test_required_and_type(self) -> None:
        path = self.write("a,b\n,x\n")
        code, out, _ = self.run_main("check", path, "--required", "a", "--type", "b=int")
        self.assertEqual(code, 1)
        self.assertIn("empty-required", out)
        self.assertIn("bad-type", out)

    def test_delimiter(self) -> None:
        code, out, _ = self.run_main("check", self.write("a;b\n1;2\n"), "--delimiter", ";")
        self.assertEqual((code, out), (0, ""))

    def test_malformed_names_line(self) -> None:
        code, _, err = self.run_main("check", self.write('a\n"x\n'))
        self.assertEqual(code, 2)
        self.assertIn("line 2", err)

    def test_missing_file(self) -> None:
        code, _, err = self.run_main("check", os.path.join(self.dir.name, "nope.csv"))
        self.assertEqual(code, 2)
        self.assertIn("csv_tool:", err)

    def test_bad_type_spec(self) -> None:
        code, _, err = self.run_main("check", self.write("a\n1\n"), "--type", "a")
        self.assertEqual(code, 2)
        self.assertIn("COL=TYPE", err)

    def test_unknown_type(self) -> None:
        code, _, err = self.run_main("check", self.write("a\n1\n"), "--type", "a=bool")
        self.assertEqual(code, 2)
        self.assertIn("unknown type", err)

    def test_bad_delimiter(self) -> None:
        code, _, _ = self.run_main("check", self.write("a\n"), "--delimiter", "ab")
        self.assertEqual(code, 2)


class Reformat(Cli):
    def test_minimal_quoting(self) -> None:
        path = self.write('a,b\n"plain","x,y"\n\n"q""t",2\n')
        code, out, _ = self.run_main("reformat", path)
        self.assertEqual(code, 0)
        self.assertEqual(out, 'a,b\nplain,"x,y"\n"q""t",2\n')

    def test_change_delimiter(self) -> None:
        code, out, _ = self.run_main(
            "reformat", self.write("a;b\n1;x,y\n"), "--delimiter", ";", "--out-delimiter", ","
        )
        self.assertEqual((code, out), (0, 'a,b\n1,"x,y"\n'))

    def test_bad_out_delimiter(self) -> None:
        path = self.write("a,b\n1,2\n")
        for bad in ('"', "ab", ""):
            code, out, err = self.run_main("reformat", path, "--out-delimiter", bad)
            self.assertEqual((code, out), (2, ""), bad)
            self.assertIn("invalid delimiter", err)

    def test_malformed(self) -> None:
        code, _, err = self.run_main("reformat", self.write('a\nx"y\n'))
        self.assertEqual(code, 2)
        self.assertIn("line 2", err)


class Usage(Cli):
    def test_no_command(self) -> None:
        code, _, _ = self.run_main()
        self.assertEqual(code, 2)

    def test_unknown_command(self) -> None:
        code, _, _ = self.run_main("frobnicate")
        self.assertEqual(code, 2)


if __name__ == "__main__":
    unittest.main()
