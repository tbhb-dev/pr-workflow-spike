// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package slug

import "testing"

func TestMake(t *testing.T) {
	cases := map[string]string{
		"Hello, World!":   "hello-world",
		"  spaced   out ": "spaced-out",
		"A1 b2":           "a1-b2",
		"":                "",
	}
	for in, want := range cases {
		if got := Make(in); got != want {
			t.Errorf("Make(%q) = %q, want %q", in, got, want)
		}
	}
}
