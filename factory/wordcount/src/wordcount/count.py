# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""The counting function."""


def count_words(text: str | None) -> int:
    """Return the number of whitespace-separated words in text.

    A token with no letter or digit in it is not a word.
    None counts as 0 words. Any other non-str input raises TypeError.
    """
    if text is None:
        return 0
    if not isinstance(text, str):
        raise TypeError(f"count_words expects str or None, got {type(text).__name__}")
    return sum(1 for token in text.split() if any(c.isalnum() for c in token))


def count_lines(text: str) -> int:
    """Return the number of non-empty lines in text.

    A line with only whitespace is empty.
    """
    return sum(1 for line in text.splitlines() if line.strip())
