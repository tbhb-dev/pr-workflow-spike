// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package model holds the plain data types the service's parts share: what the webhook receiver
// saw, what the NATS consumer did with each event, and what each worker instance reports.
package model

import "time"

// Delivery is one GitHub webhook delivery as the receiver saw it.
type Delivery struct {
	ID         string    `json:"id"`          // X-GitHub-Delivery
	Event      string    `json:"event"`       // X-GitHub-Event
	Action     string    `json:"action"`      // payload action, may be empty
	Repo       string    `json:"repo"`        // owner/name
	PR         int       `json:"pr"`          // 0 when the event has no PR number
	ReceivedAt time.Time `json:"received_at"` //
	Verified   bool      `json:"verified"`    // the HMAC matched
	Published  bool      `json:"published"`   // JetStream acknowledged the publish
	Duplicate  bool      `json:"duplicate"`   // JetStream reported a duplicate (same Nats-Msg-Id)
	Note       string    `json:"note"`        // why it was refused, if it was
}

// EventRecord is one NATS event as the consumer handled it. One record per (stream sequence).
type EventRecord struct {
	Subject    string    `json:"subject"`
	Seq        uint64    `json:"seq"`         // stream sequence
	DeliveryID string    `json:"delivery_id"` // the Nats-Msg-Id, i.e. the GitHub delivery
	Instance   string    `json:"instance"`    // which service instance handled it last
	NumDeliver uint64    `json:"num_deliver"` // JetStream's delivery count at the last delivery
	Ack        string    `json:"ack"`         // "pending", "acked", "nak", "term"
	Action     string    `json:"action"`      // what it did: "signal_with_start pr/…", "signal …", "ignored"
	At         time.Time `json:"at"`
}

// WorkerStatus is what one service instance reports about itself every few seconds.
type WorkerStatus struct {
	Instance    string    `json:"instance"`     // e.g. "edge", "worker"
	Host        string    `json:"host"`         // the stand-in host name, e.g. "spikehost-a"
	Class       string    `json:"class"`        // the host class
	Queues      []string  `json:"queues"`       // every Temporal task queue this instance polls
	Roles       []string  `json:"roles"`        // "webhook", "nats", "worker", "ui"
	Leases      int       `json:"leases"`       // leases held now
	MaxRuns     int       `json:"max_runs"`     // the admission gate's ceiling
	Pressure    float64   `json:"pressure"`     // the latest pressure reading (load per core)
	PressureMax float64   `json:"pressure_max"` // the threshold above which the gate refuses
	Admitting   bool      `json:"admitting"`    // the gate would grant a claim now
	DenyReason  string    `json:"deny_reason"`  // why not, when it wouldn't
	Version     string    `json:"version"`      // build version
	At          time.Time `json:"at"`
}
