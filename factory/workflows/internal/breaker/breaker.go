// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package breaker

// State is the answer of the breaker's state query.
type State struct {
	Kind  string // Closed, Open or HalfOpen
	Until string // set when Kind is Open
}

// Result is the payload of the report signal.
type Result struct {
	OK    bool
	Class string
}

// WorkflowID returns breaker/<name>.
func WorkflowID(name string) string { return "breaker/" + name }
