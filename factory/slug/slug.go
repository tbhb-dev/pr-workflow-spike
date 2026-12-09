// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package slug turns titles into URL-safe slugs.
package slug

import "strings"

// Make lowercases s and joins its letters and digits with single hyphens.
func Make(s string) string {
	var out []rune
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && len(out) > 0 {
				out = append(out, '-')
			}
			out = append(out, r)
			dash = false
		} else {
			dash = true
		}
	}
	return string(out)
}

// Truncate cuts s to at most max bytes and never leaves a trailing hyphen.
func Truncate(s string, max int) string {
	if max < 0 {
		max = 0
	}
	if len(s) > max {
		s = s[:max]
	}
	return strings.TrimRight(s, "-")
}
