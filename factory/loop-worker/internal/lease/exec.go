// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package lease

import (
	"os/exec"
	"strings"
)

func execOutput(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(b)), err
}
