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

func TestReverse(t *testing.T) {
	cases := map[string]string{
		"abc":   "cba",
		"héllo": "olléh",
		"":      "",
	}
	for in, want := range cases {
		if got := Reverse(in); got != want {
			t.Errorf("Reverse(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"shorter than max", "hello-world", 20, "hello-world"},
		{"exact length", "hello-world", 11, "hello-world"},
		{"plain cut", "hello-world", 8, "hello-wo"},
		{"cut lands on hyphen", "hello-world", 6, "hello"},
		{"cut after hyphen", "hello-world", 7, "hello-w"},
		{"zero", "hello", 0, ""},
		{"negative", "hello", -3, ""},
		{"empty", "", 5, ""},
		{"only hyphen kept", "a-b", 2, "a"},
	}
	for _, c := range cases {
		if got := Truncate(c.in, c.max); got != c.want {
			t.Errorf("%s: Truncate(%q, %d) = %q, want %q", c.name, c.in, c.max, got, c.want)
		}
	}
}
