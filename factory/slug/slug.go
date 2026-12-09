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

// MakeN returns Make(s) cut to at most n characters, never ending in a hyphen.
// It returns an empty string when n <= 0.
func MakeN(s string, n int) string {
	if n <= 0 {
		return ""
	}
	out := Make(s)
	if len(out) > n {
		out = out[:n]
	}
	return strings.TrimRight(out, "-")
}
