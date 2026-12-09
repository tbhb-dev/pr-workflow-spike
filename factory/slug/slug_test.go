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

func TestMakeN(t *testing.T) {
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"shorter than n", "Hello, World!", 20, "hello-world"},
		{"exact length", "Hello, World!", 11, "hello-world"},
		{"cut mid word", "Hello, World!", 8, "hello-wo"},
		{"cut leaves hyphen", "Hello, World!", 6, "hello"},
		{"zero", "Hello", 0, ""},
		{"negative", "Hello", -3, ""},
		{"empty input", "", 5, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MakeN(c.in, c.n); got != c.want {
				t.Errorf("MakeN(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
			}
		})
	}
}
