# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Read CSV text into rows with a header."""

from csv_read.reader import CsvError, Table, read_csv

__all__ = ["CsvError", "Table", "read_csv"]
