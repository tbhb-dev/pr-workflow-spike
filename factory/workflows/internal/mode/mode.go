// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package mode

import "strings"

// Mode is skeleton or live.
type Mode string

const (
	Skeleton Mode = "skeleton"
	Live     Mode = "live"
)

// FromNamespace reads the mode from the Temporal namespace: a "skeleton" suffix means Skeleton.
func FromNamespace(ns string) Mode {
	if strings.HasSuffix(ns, "skeleton") {
		return Skeleton
	}
	return Live
}
