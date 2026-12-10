# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Clamp numbers into a range."""


def clamp(x: float, lo: float, hi: float) -> float:
    """Return x limited to [lo, hi]."""
    if lo > hi:
        raise ValueError("lo is above hi")
    return max(lo, min(x, hi))


__all__ = ["clamp"]
