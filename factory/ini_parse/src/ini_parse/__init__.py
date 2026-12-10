# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Parse INI text into an ordered document."""

from ini_parse.parser import Document, Entry, ParseError, Section, parse

__all__ = ["Document", "Entry", "ParseError", "Section", "parse"]
