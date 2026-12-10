# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

import contextlib
import io
import os
import tempfile
import unittest

from ini_fmt import main


def run(*argv: str) -> tuple[int, str, str]:
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = main(list(argv))
    return code, out.getvalue(), err.getvalue()


class Main(unittest.TestCase):
    def write(self, text: str) -> str:
        directory = self.enterContext(tempfile.TemporaryDirectory())
        path = os.path.join(directory, "a.ini")
        with open(path, "w", encoding="utf-8") as f:
            f.write(text)
        return path

    def test_format(self) -> None:
        code, out, err = run(self.write("[s]\nk=1\n"))
        self.assertEqual((code, out, err), (0, "[s]\nk = 1\n", ""))

    def test_lint_clean(self) -> None:
        self.assertEqual(run("--lint", self.write("[s]\nk = 1\n")), (0, "", ""))

    def test_lint_findings(self) -> None:
        code, out, _ = run("--lint", self.write("[s]\nk =\n[s]\n"))
        self.assertEqual(code, 1)
        self.assertEqual(
            out.splitlines(),
            [
                "line 2: empty-value: key 'k' has an empty value",
                "line 3: duplicate-section: section [s] already defined at line 1",
                "line 3: empty-section: section [s] has no keys",
            ],
        )

    def test_flag_position_free(self) -> None:
        path = self.write("[s]\nk=\n")
        self.assertEqual(run(path, "--lint")[0], 1)

    def test_parse_error_names_line(self) -> None:
        for flags in ((), ("--lint",)):
            code, out, err = run(*flags, self.write("[s]\nbad\n"))
            self.assertEqual((code, out), (2, ""))
            self.assertIn("line 2:", err)

    def test_missing_file(self) -> None:
        code, _, err = run("/nonexistent/x.ini")
        self.assertEqual(code, 2)
        self.assertIn("ini_fmt:", err)

    def test_usage(self) -> None:
        for argv in ((), ("--lint",), ("a", "b")):
            code, _, err = run(*argv)
            self.assertEqual(code, 2)
            self.assertIn("usage:", err)


if __name__ == "__main__":
    unittest.main()
