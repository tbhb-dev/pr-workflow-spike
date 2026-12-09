// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package slug turns titles into URL-safe slugs.
//
// Make applies these rules:
//   - The input is lowercased.
//   - Only the ASCII letters a-z and digits 0-9 are kept.
//   - Every other character, including non-ASCII letters, is a separator.
//   - A run of separators becomes a single hyphen.
//   - Leading and trailing separators are dropped, so the result never
//     starts or ends with a hyphen.
//   - An input with no letters or digits gives the empty string.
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

// Reverse returns s with its runes in reverse order.
func Reverse(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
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
