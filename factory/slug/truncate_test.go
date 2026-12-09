// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package slug

import "testing"

func TestTruncate(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"hello-world", 20, "hello-world"},
		{"hello-world", 11, "hello-world"},
		{"hello-world", 8, "hello"},
		{"hello-world", 5, "hello"},
		{"hello-world", 7, "hello"},
		{"helloworld", 4, "hell"},
		{"-abc", 2, "-a"},
		{"hello", 0, ""},
		{"hello", -1, ""},
		{"", 3, ""},
	}
	for _, c := range cases {
		if got := Truncate(c.in, c.n); got != c.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
