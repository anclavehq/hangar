package events

import (
	"context"
	"sync"
	"testing"
)

func TestUnsubscribeDropsCursorAndReleasesRecords(t *testing.T) {
	o := openTestOutbox(t)
	kept, err := o.Subscribe("kept")
	if err != nil {
		t.Fatalf("Subscribe kept: %v", err)
	}
	if _, err := o.Subscribe("gone"); err != nil {
		t.Fatalf("Subscribe gone: %v", err)
	}

	last := appendRecord(t, o, Record{Bucket: "b", Key: "k", Name: ObjectCreatedPut})
	if err := kept.Ack(last); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	if got := countRecords(t, o); got != 1 {
		t.Fatalf("records before unsubscribe = %d, want 1", got)
	}

	if err := o.Unsubscribe("gone"); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}

	if got := countRecords(t, o); got != 0 {
		t.Fatalf("records after unsubscribe = %d, want 0", got)
	}
	cursors, err := readCursors(o.db)
	if err != nil {
		t.Fatalf("readCursors: %v", err)
	}
	if _, ok := cursors["gone"]; ok {
		t.Error("cursor of the unsubscribed consumer kept")
	}
	if _, err := o.Subscribe("gone"); err != nil {
		t.Fatalf("Subscribe after Unsubscribe: %v", err)
	}
}

func TestConsumeLaneKeyRunsKeysInParallelInOrder(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("keys")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	const perKey = 5
	keys := []string{"a", "b"}
	for range perKey {
		for _, k := range keys {
			appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut})
		}
	}

	bothStarted := make(chan struct{})
	var mu sync.Mutex
	started := map[string]bool{}
	var startOnce sync.Once
	h := newRecordingHandler(perKey*len(keys), 0)
	gate := HandlerFunc(func(ctx context.Context, rec Record) error {
		mu.Lock()
		started[rec.Key] = true
		if len(started) == len(keys) {
			startOnce.Do(func() { close(bothStarted) })
		}
		mu.Unlock()

		select {
		case <-bothStarted:
		case <-ctx.Done():
			return ctx.Err()
		}
		return h.Deliver(ctx, rec)
	})

	runConsumer(t, sub, gate, ConsumerOptions{Concurrency: 2, LaneKey: func(r Record) string { return r.Key }})
	waitDone(t, h.done)

	h.mu.Lock()
	defer h.mu.Unlock()
	last := map[string]uint64{}
	for _, rec := range h.delivered {
		if rec.Sequence <= last[rec.Key] {
			t.Fatalf("key %s delivered %d after %d", rec.Key, rec.Sequence, last[rec.Key])
		}
		last[rec.Key] = rec.Sequence
	}
}
