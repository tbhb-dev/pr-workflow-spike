# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Clamp every number of a sequence."""

from stk_core import clamp


def clamp_all(xs: list[float], lo: float, hi: float) -> list[float]:
    """Return each x limited to [lo, hi]."""
    return [clamp(x, lo, hi) for x in xs]


__all__ = ["clamp_all"]
