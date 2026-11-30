package events

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func openTestOutbox(t *testing.T) *Outbox {
	t.Helper()
	testutil.SetupDB(t)

	o, err := Open(database.LocalStore())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return o
}

func appendRecord(t *testing.T, o *Outbox, rec Record) uint64 {
	t.Helper()

	p, err := o.Prepare(rec)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p == nil {
		t.Fatal("Prepare returned no pending record while a consumer is subscribed")
	}
	defer p.Release()

	if err := o.db.ApplyBatch(p.Ops()); err != nil {
		t.Fatalf("ApplyBatch: %v", err)
	}
	return p.seq
}

func nextWithin(t *testing.T, sub *Subscription, limit int) []Record {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	records, err := sub.Next(ctx, limit)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	return records
}

func countRecords(t *testing.T, o *Outbox) int {
	t.Helper()

	records, err := o.read(0, ^uint64(0), 1<<20)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return len(records)
}

func TestPrepareWithoutConsumersWritesNothing(t *testing.T) {
	o := openTestOutbox(t)

	p, err := o.Prepare(Record{Bucket: "b", Key: "k", Name: ObjectCreatedPut})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p != nil || p.Ops() != nil {
		t.Fatalf("Prepare without consumers = %+v, want nil", p)
	}
	p.Release()
}

func TestNextReturnsRecordsInSequenceOrder(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("ordered")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	keys := []string{"a", "b", "c", "d", "e"}
	for _, k := range keys {
		appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut})
	}

	tests := []struct {
		name  string
		limit int
		want  []string
	}{
		{name: "first page", limit: 2, want: []string{"a", "b"}},
		{name: "second page", limit: 2, want: []string{"c", "d"}},
		{name: "tail", limit: 10, want: []string{"e"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			records := nextWithin(t, sub, tt.limit)
			if len(records) != len(tt.want) {
				t.Fatalf("got %d records, want %d", len(records), len(tt.want))
			}
			for i, rec := range records {
				if rec.Key != tt.want[i] {
					t.Errorf("record %d key=%q want %q", i, rec.Key, tt.want[i])
				}
				if i > 0 && rec.Sequence <= records[i-1].Sequence {
					t.Errorf("sequence %d not after %d", rec.Sequence, records[i-1].Sequence)
				}
			}
			if err := sub.Ack(records[len(records)-1].Sequence); err != nil {
				t.Fatalf("Ack: %v", err)
			}
		})
	}
}

func TestNextHidesRecordsBehindAnUncommittedSequence(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("watermark")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	slow, err := o.Prepare(Record{Bucket: "b", Key: "slow", Name: ObjectCreatedPut})
	if err != nil {
		t.Fatalf("Prepare slow: %v", err)
	}
	appendRecord(t, o, Record{Bucket: "b", Key: "fast", Name: ObjectCreatedPut})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if records, err := sub.Next(ctx, 10); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Next while an earlier commit is in flight = %v, %v; want deadline", records, err)
	}

	if err := o.db.ApplyBatch(slow.Ops()); err != nil {
		t.Fatalf("ApplyBatch slow: %v", err)
	}
	slow.Release()

	records := nextWithin(t, sub, 10)
	if len(records) != 2 || records[0].Key != "slow" || records[1].Key != "fast" {
		t.Fatalf("records after release = %+v, want slow then fast", records)
	}
}

func TestNextSkipsSequencesWhoseCommitFailed(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("gaps")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	failed, err := o.Prepare(Record{Bucket: "b", Key: "never", Name: ObjectCreatedPut})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	failed.Release()
	appendRecord(t, o, Record{Bucket: "b", Key: "kept", Name: ObjectCreatedPut})

	records := nextWithin(t, sub, 10)
	if len(records) != 1 || records[0].Key != "kept" {
		t.Fatalf("records = %+v, want only kept", records)
	}
}

func TestCursorAndSequenceSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store")

	db, err := database.NewPebbleDBWithSync(path, false)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	o, err := Open(db)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sub, err := o.Subscribe("durable")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	var seqs []uint64
	for _, k := range []string{"a", "b", "c"} {
		seqs = append(seqs, appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut}))
	}
	if err := sub.Ack(seqs[0]); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db, err = database.NewPebbleDBWithSync(path, false)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	o, err = Open(db)
	if err != nil {
		t.Fatalf("Open after restart: %v", err)
	}
	sub, err = o.Subscribe("durable")
	if err != nil {
		t.Fatalf("Subscribe after restart: %v", err)
	}

	records := nextWithin(t, sub, 10)
	if len(records) != 2 || records[0].Key != "b" || records[1].Key != "c" {
		t.Fatalf("records after restart = %+v, want b and c", records)
	}

	next := appendRecord(t, o, Record{Bucket: "b", Key: "d", Name: ObjectCreatedPut})
	if next <= seqs[len(seqs)-1] {
		t.Fatalf("sequence after restart = %d, want above %d", next, seqs[len(seqs)-1])
	}
}

func TestAckPrunesRecordsOnceEveryConsumerPassedThem(t *testing.T) {
	o := openTestOutbox(t)
	first, err := o.Subscribe("first")
	if err != nil {
		t.Fatalf("Subscribe first: %v", err)
	}
	second, err := o.Subscribe("second")
	if err != nil {
		t.Fatalf("Subscribe second: %v", err)
	}

	var last uint64
	for _, k := range []string{"a", "b", "c"} {
		last = appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut})
	}

	tests := []struct {
		name string
		sub  *Subscription
		want int
	}{
		{name: "one consumer acked", sub: first, want: 3},
		{name: "every consumer acked", sub: second, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.sub.Ack(last); err != nil {
				t.Fatalf("Ack: %v", err)
			}
			if got := countRecords(t, o); got != tt.want {
				t.Fatalf("records left = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRetainConsumersDropsStaleCursors(t *testing.T) {
	o := openTestOutbox(t)
	for _, name := range []string{"kept", "stale"} {
		if _, err := o.Subscribe(name); err != nil {
			t.Fatalf("Subscribe %s: %v", name, err)
		}
	}

	if err := o.RetainConsumers([]string{"kept"}); err != nil {
		t.Fatalf("RetainConsumers: %v", err)
	}

	cursors, err := readCursors(o.db)
	if err != nil {
		t.Fatalf("readCursors: %v", err)
	}
	if _, ok := cursors["stale"]; ok {
		t.Error("stale cursor kept")
	}
	if _, ok := cursors["kept"]; !ok {
		t.Error("retained cursor dropped")
	}
}

func TestSubscribeTwiceFails(t *testing.T) {
	o := openTestOutbox(t)
	if _, err := o.Subscribe("once"); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if _, err := o.Subscribe("once"); !errors.Is(err, ErrConsumerExists) {
		t.Fatalf("second Subscribe err=%v want %v", err, ErrConsumerExists)
	}
}

func TestStatusReportsBacklogAndOldestPending(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("status")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	oldest := time.UnixMilli(time.Now().Add(-time.Minute).UnixMilli())
	appendRecord(t, o, Record{Bucket: "b", Key: "a", Name: ObjectCreatedPut, TimeMilli: oldest.UnixMilli()})
	appendRecord(t, o, Record{Bucket: "b", Key: "b", Name: ObjectCreatedPut, TimeMilli: time.Now().UnixMilli()})

	st, err := sub.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Backlog != 2 {
		t.Errorf("Backlog=%d want 2", st.Backlog)
	}
	if !st.OldestPending.Equal(oldest) {
		t.Errorf("OldestPending=%v want %v", st.OldestPending, oldest)
	}
}
