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
		{"hello-world", 11, "hello-world"},
		{"hello-world", 20, "hello-world"},
		{"hello-world", 8, "hello"},
		{"hello-world", 5, "hello"},
		{"hello-world", 6, "hello"},
		{"helloworld", 5, "hello"},
		{"a-b-c", 3, "a-b"},
		{"hello-world", 0, ""},
		{"hello-world", -1, ""},
		{"", 3, ""},
	}
	for _, c := range cases {
		if got := Truncate(c.in, c.n); got != c.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
