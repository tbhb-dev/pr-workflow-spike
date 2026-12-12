// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package events

import "context"

// Kind is a catalog event kind.
type Kind string

// The shared kinds that no entity prefixes.
const (
	BreakerOpened  Kind = "breaker_opened"
	BreakerProbed  Kind = "breaker_probed"
	BreakerClosed  Kind = "breaker_closed"
	IncidentRaised Kind = "incident_raised"
)

// Decided, ChildEnded, Ended and Fault build the per-entity kinds, such as issue_decided.
func Decided(entity string) Kind    { return Kind(entity + "_decided") }
func ChildEnded(entity string) Kind { return Kind(entity + "_child_ended") }
func Ended(entity string) Kind      { return Kind(entity + "_ended") }
func Fault(entity string) Kind      { return Kind(entity + "_fault") }

// Event is the catalog envelope. Its idempotency key is the workflow ID, the row ID and Seq.
type Event struct {
	Kind       Kind
	WorkflowID string // the root workflow ID is the correlation ID
	RowID      string
	Seq        int
	Data       any
}

// Recorder is the RecordEvent activity, on the workflows-events queue.
type Recorder interface {
	RecordEvent(ctx context.Context, e Event) error
}
