// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package sli

import (
	"fmt"
	"math"
)

// MinEvents is the count a node needs before the target rule sets a target (SLO design C, step 1).
const MinEvents = 100

// RuleTarget applies the SLO design's target rule (part C): baseline minus two standard errors, rounded down to
// 0.01, never above baseline minus 0.02. ok is false (measured only) under MinEvents events or when the target
// is 0 or below.
func RuleTarget(p float64, n int) (target float64, ok bool) {
	if n < MinEvents {
		return 0, false
	}
	se := math.Sqrt(p * (1 - p) / float64(n))
	t := math.Min(p-2*se, p-0.02)
	t = math.Floor(t*100+1e-9) / 100
	if t <= 0 {
		return 0, false
	}
	return t, true
}

// SuggestLine prints the rule's output for one node.
func SuggestLine(id string, good, total int) string {
	if total == 0 {
		return fmt.Sprintf("%-26s n=0: measured only (no events)", id)
	}
	p := float64(good) / float64(total)
	t, ok := RuleTarget(p, total)
	if !ok {
		return fmt.Sprintf("%-26s p=%.3f n=%d: measured only (rule needs n>=%d and a target above 0)", id, p, total, MinEvents)
	}
	return fmt.Sprintf("%-26s p=%.3f n=%d: rule target %.2f (spike-measured n=%d)", id, p, total, t, total)
}
