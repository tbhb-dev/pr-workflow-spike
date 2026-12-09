// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"strings"
	"testing"
)

func TestBuildLabel(t *testing.T) {
	old := BuildID
	t.Cleanup(func() { BuildID = old })
	for _, tc := range []struct{ id, want string }{{"", "unversioned"}, {"b-abc123", "b-abc123"}} {
		BuildID = tc.id
		var sb strings.Builder
		if err := tmpl.ExecuteTemplate(&sb, "head", nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sb.String(), tc.want) {
			t.Errorf("BuildID %q: page head lacks %q", tc.id, tc.want)
		}
	}
}
