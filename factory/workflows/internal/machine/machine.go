// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package machine

import (
	"errors"
	"fmt"
	"slices"
)

// ErrNoRow means no row accepts the event.
var ErrNoRow = errors.New("machine: no row accepts the event")

// Row is one transition. An empty From means any open stage, an empty To means stay.
type Row[S ~string, K ~string, E any] struct {
	ID      string
	From    []S
	Event   K
	Guard   string
	To      S
	Effects []E
	Reqs    []string
}

// Table is the rows plus the events each stage ignores.
type Table[S ~string, K ~string, E any] struct {
	Rows   []Row[S, K, E]
	Ignore map[K][]S
}

// Candidates lists the rows that may take the event in the stage.
func (t Table[S, K, E]) Candidates(stage S, kind K) (out []Row[S, K, E]) {
	for _, r := range t.Rows {
		if r.Event == kind && (len(r.From) == 0 || slices.Contains(r.From, stage)) {
			out = append(out, r)
		}
	}
	return out
}

// Ignored reports whether the stage drops the event.
func (t Table[S, K, E]) Ignored(stage S, kind K) bool { return slices.Contains(t.Ignore[kind], stage) }

// CheckTotal fails on the first stage and event pair with neither a row nor an ignore entry.
func CheckTotal[S ~string, K ~string, E any](t Table[S, K, E], stages []S, kinds []K) error {
	for _, s := range stages {
		for _, k := range kinds {
			if len(t.Candidates(s, k)) == 0 && !t.Ignored(s, k) {
				return fmt.Errorf("machine: not total: no row or ignore for %s/%s", s, k)
			}
		}
	}
	return nil
}

// Mermaid draws the table as a state diagram. It is a stub until the diagram slice.
func Mermaid[S ~string, K ~string, E any](Table[S, K, E]) string { return "stateDiagram-v2\n" }
