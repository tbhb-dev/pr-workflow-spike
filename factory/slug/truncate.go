// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package slug

import "strings"

// Truncate cuts an already-made slug to at most n characters. It cuts at a
// hyphen boundary where it can, and otherwise cuts at n.
func Truncate(slug string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(slug) <= n {
		return slug
	}
	if slug[n] == '-' {
		return slug[:n]
	}
	if i := strings.LastIndexByte(slug[:n], '-'); i > 0 {
		return slug[:i]
	}
	return slug[:n]
}
