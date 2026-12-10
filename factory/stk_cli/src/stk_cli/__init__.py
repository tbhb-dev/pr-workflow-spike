# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

"""Print the arguments clamped to [0, 10]."""

import sys

from stk_ext import clamp_all


def main(argv: list[str]) -> str:
    """Return the clamped numbers, space separated."""
    return " ".join(f"{v:g}" for v in clamp_all([float(a) for a in argv], 0, 10))


if __name__ == "__main__":
    print(main(sys.argv[1:]))
