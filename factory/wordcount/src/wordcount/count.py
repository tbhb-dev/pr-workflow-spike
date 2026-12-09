# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""The counting function."""


def count_words(text: str) -> int:
    """Return the number of whitespace-separated words in text.

    A token with no letter or digit in it is not a word.
    """
    return sum(1 for token in text.split() if any(c.isalnum() for c in token))
