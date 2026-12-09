// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package events is the JetStream side: the EVENTS stream, publish with the delivery ID as Nats-Msg-Id,
// the queue-group durable consumer, and the small key-value logs the UI and the tests read.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/model"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

const (
	StreamName = "EVENTS"
	Subject    = "events.github.>"
	Durable    = "spike-consumer"
	Queue      = "spike-consumers"
)

// Bus is a connection plus its JetStream context and the three KV buckets.
type Bus struct {
	NC         *nats.Conn
	JS         nats.JetStreamContext
	deliveries nats.KeyValue // webhook deliveries by delivery id
	records    nats.KeyValue // consumer records by stream sequence
	status     nats.KeyValue // worker status by instance
	Applied    nats.KeyValue // one key per (workflow, delivery) the workflows applied
}

// Connect connects and makes sure the stream and buckets exist. It retries until ctx ends, because
// the service may start before NATS does.
func Connect(ctx context.Context, url string) (*Bus, error) {
	var nc *nats.Conn
	var err error
	for {
		nc, err = nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(time.Second), nats.Name("loop-worker"))
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(time.Second):
		}
	}
	js, err := nc.JetStream()
	if err != nil {
		return nil, err
	}
	b := &Bus{NC: nc, JS: js}
	if _, err := js.StreamInfo(StreamName); err != nil {
		_, err = js.AddStream(&nats.StreamConfig{
			Name: StreamName, Subjects: []string{Subject}, Storage: nats.FileStorage,
			Retention: nats.LimitsPolicy, Duplicates: 24 * time.Hour, MaxAge: 7 * 24 * time.Hour,
		})
		if err != nil {
			return nil, fmt.Errorf("add stream: %w", err)
		}
	}
	kv := func(name string, ttl time.Duration) (nats.KeyValue, error) {
		if k, err := js.KeyValue(name); err == nil {
			return k, nil
		}
		return js.CreateKeyValue(&nats.KeyValueConfig{Bucket: name, TTL: ttl, Storage: nats.FileStorage})
	}
	if b.deliveries, err = kv("DELIVERIES", 7*24*time.Hour); err != nil {
		return nil, err
	}
	if b.records, err = kv("RECORDS", 7*24*time.Hour); err != nil {
		return nil, err
	}
	if b.status, err = kv("STATUS", time.Minute); err != nil {
		return nil, err
	}
	if b.Applied, err = kv("APPLIED", 7*24*time.Hour); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Bus) Close() { b.NC.Close() }

// Publish puts one event on the stream with the delivery ID as the message ID. Duplicate is true when
// JetStream had already seen that ID.
func (b *Bus) Publish(ev wf.Event) (dup bool, err error) {
	data, _ := json.Marshal(ev)
	ack, err := b.JS.PublishMsg(&nats.Msg{
		Subject: "events.github." + ev.Event, Data: data,
		Header: nats.Header{nats.MsgIdHdr: []string{ev.DeliveryID}},
	})
	if err != nil {
		return false, err
	}
	return ack.Duplicate, nil
}

func key(s string) string { return strings.NewReplacer(":", "_", " ", "_", "@", "_").Replace(s) }

func put(kv nats.KeyValue, k string, v any) {
	b, _ := json.Marshal(v)
	_, _ = kv.Put(key(k), b)
}

func list[T any](kv nats.KeyValue, n int, at func(T) time.Time) []T {
	keys, err := kv.Keys()
	if err != nil {
		return nil
	}
	var out []T
	for _, k := range keys {
		e, err := kv.Get(k)
		if err != nil {
			continue
		}
		var v T
		if json.Unmarshal(e.Value(), &v) == nil {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return at(out[i]).After(at(out[j])) })
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

func (b *Bus) RecordDelivery(d model.Delivery) { put(b.deliveries, d.ID, d) }
func (b *Bus) Deliveries(n int) []model.Delivery {
	return list(b.deliveries, n, func(d model.Delivery) time.Time { return d.ReceivedAt })
}

func (b *Bus) RecordEvent(r model.EventRecord) { put(b.records, fmt.Sprintf("%020d", r.Seq), r) }
func (b *Bus) EventRecords(n int) []model.EventRecord {
	return list(b.records, n, func(r model.EventRecord) time.Time { return r.At })
}

func (b *Bus) ReportStatus(s model.WorkerStatus) { put(b.status, s.Instance, s) }
func (b *Bus) Workers() []model.WorkerStatus {
	return list(b.status, 0, func(s model.WorkerStatus) time.Time { return s.At })
}

// MarkApplied records that a workflow applied a delivery. Create fails when the key exists, so a retried
// activity writes once; ErrKeyExists means "already recorded".
func (b *Bus) MarkApplied(workflowID, delivery string) error {
	_, err := b.Applied.Create(key(workflowID+"."+delivery), []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	if errors.Is(err, nats.ErrKeyExists) {
		return nil
	}
	return err
}

// AppliedKeys lists every applied key.
func (b *Bus) AppliedKeys() []string {
	k, _ := b.Applied.Keys()
	sort.Strings(k)
	return k
}

// Summary is the stream and consumer in one line for the UI.
func (b *Bus) Summary() (msgs, consumers, ackPending, redelivered uint64, name string, err error) {
	si, err := b.JS.StreamInfo(StreamName)
	if err != nil {
		return
	}
	msgs, consumers = si.State.Msgs, uint64(si.State.Consumers)
	if ci, e := b.JS.ConsumerInfo(StreamName, Durable); e == nil {
		ackPending, redelivered, name = uint64(ci.NumAckPending), uint64(ci.NumRedelivered), ci.Name
	}
	return
}

// Handler routes one event. A returned error means "do not ack": JetStream redelivers.
type Handler func(ctx context.Context, ev wf.Event, seq uint64, numDeliver uint64) (action string, err error)

// Consume runs the durable queue-group consumer until ctx ends. MaxAckPending(1) makes it one at a time,
// and ack comes only after the handler (the Temporal call) returned.
func (b *Bus) Consume(ctx context.Context, instance string, ackWait time.Duration, h Handler) error {
	sub, err := b.JS.QueueSubscribe(Subject, Queue, func(m *nats.Msg) {
		md, err := m.Metadata()
		if err != nil {
			_ = m.Term()
			return
		}
		var ev wf.Event
		if json.Unmarshal(m.Data, &ev) != nil {
			b.RecordEvent(model.EventRecord{Subject: m.Subject, Seq: md.Sequence.Stream, Instance: instance, NumDeliver: md.NumDelivered, Ack: "term", Action: "undecodable", At: time.Now().UTC()})
			_ = m.Term()
			return
		}
		rec := model.EventRecord{Subject: m.Subject, Seq: md.Sequence.Stream, DeliveryID: ev.DeliveryID, Instance: instance, NumDeliver: md.NumDelivered, Ack: "pending", At: time.Now().UTC()}
		b.RecordEvent(rec)
		cctx, cancel := context.WithTimeout(ctx, ackWait-time.Second)
		action, err := h(cctx, ev, md.Sequence.Stream, md.NumDelivered)
		cancel()
		rec.Action = action
		if err != nil {
			rec.Ack, rec.Action = "nak", err.Error()
			b.RecordEvent(rec)
			_ = m.NakWithDelay(2 * time.Second)
			return
		}
		if err := m.AckSync(); err != nil {
			rec.Ack = "ack_failed"
			b.RecordEvent(rec)
			return
		}
		rec.Ack = "acked"
		b.RecordEvent(rec)
	}, nats.Durable(Durable), nats.ManualAck(), nats.AckExplicit(), nats.MaxAckPending(1), nats.AckWait(ackWait),
		nats.DeliverAll(), nats.ReplayInstant())
	if err != nil {
		return err
	}
	<-ctx.Done()
	_ = sub.Drain()
	return nil
}

// AgentSubject is where agent reports are published: spike.agent.<kind>. It is core NATS, outside the
// EVENTS stream, which only holds GitHub deliveries.
func AgentSubject(kind string) string { return "spike.agent." + kind }

// PublishAgent publishes one agent report.
func (b *Bus) PublishAgent(kind string, data []byte) error {
	return b.NC.Publish(AgentSubject(kind), data)
}
