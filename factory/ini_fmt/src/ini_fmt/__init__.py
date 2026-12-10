# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Format and lint INI files."""

from ini_fmt.cli import main
from ini_fmt.format import format_text

__all__ = ["format_text", "main"]
