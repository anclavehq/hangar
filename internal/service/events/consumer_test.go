package events

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordingHandler struct {
	mu        sync.Mutex
	failFirst int
	attempts  int
	delivered []Record
	done      chan struct{}
	want      int
}

func newRecordingHandler(want, failFirst int) *recordingHandler {
	return &recordingHandler{want: want, failFirst: failFirst, done: make(chan struct{})}
}

func (h *recordingHandler) Deliver(_ context.Context, rec Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.attempts++
	if h.attempts <= h.failFirst {
		return errors.New("target unavailable")
	}

	h.delivered = append(h.delivered, rec)
	if len(h.delivered) == h.want {
		close(h.done)
	}
	return nil
}

func runConsumer(t *testing.T, sub *Subscription, h Handler, opts ConsumerOptions) context.CancelFunc {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		Consume(ctx, sub, h, opts)
	}()

	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			t.Error("consumer did not stop after cancel")
		}
	})
	return cancel
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("consumer did not deliver in time")
	}
}

func TestConsumeRetriesWithBackoffThenAcks(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("retry")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	seq := appendRecord(t, o, Record{Bucket: "b", Key: "k", Name: ObjectCreatedPut})

	h := newRecordingHandler(1, 2)
	runConsumer(t, sub, h, ConsumerOptions{MinBackoff: time.Millisecond, MaxBackoff: 4 * time.Millisecond})
	waitDone(t, h.done)

	deadline := time.Now().Add(2 * time.Second)
	for {
		st, err := sub.Status()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.Cursor == seq {
			if st.Delivered != 1 || st.LastError == "" {
				t.Fatalf("status=%+v want one delivery and the last failure recorded", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cursor=%d never reached %d", st.Cursor, seq)
		}
		time.Sleep(time.Millisecond)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.attempts != 3 {
		t.Fatalf("attempts=%d want 3", h.attempts)
	}
}

func TestConsumeKeepsPerBucketOrder(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("lanes")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	const perBucket = 20
	for i := range perBucket {
		for _, b := range []string{"x", "y", "z"} {
			appendRecord(t, o, Record{Bucket: b, Key: string(rune('a' + i)), Name: ObjectCreatedPut})
		}
	}

	h := newRecordingHandler(perBucket*3, 0)
	runConsumer(t, sub, h, ConsumerOptions{BatchSize: 7, Concurrency: 3})
	waitDone(t, h.done)

	h.mu.Lock()
	defer h.mu.Unlock()
	last := map[string]uint64{}
	for _, rec := range h.delivered {
		if rec.Sequence <= last[rec.Bucket] {
			t.Fatalf("bucket %s delivered %d after %d", rec.Bucket, rec.Sequence, last[rec.Bucket])
		}
		last[rec.Bucket] = rec.Sequence
	}
}

func TestConsumeSkipsIrrelevantRecordsWithoutCountingThem(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("skip")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	seq := appendRecord(t, o, Record{Bucket: "b", Key: "k", Name: ObjectCreatedPut})

	seen := make(chan struct{})
	var once sync.Once
	h := HandlerFunc(func(context.Context, Record) error {
		once.Do(func() { close(seen) })
		return ErrSkip
	})
	runConsumer(t, sub, h, ConsumerOptions{})
	waitDone(t, seen)

	deadline := time.Now().Add(2 * time.Second)
	for {
		st, err := sub.Status()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.Cursor == seq {
			if st.Delivered != 0 {
				t.Fatalf("Delivered=%d want 0 for skipped records", st.Delivered)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("cursor=%d never reached %d", st.Cursor, seq)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestConsumeWaitsWhileIngestIsSaturated(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("saturated")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	appendRecord(t, o, Record{Bucket: "b", Key: "k", Name: ObjectCreatedPut})

	var saturated atomic.Bool
	saturated.Store(true)

	h := newRecordingHandler(1, 0)
	runConsumer(t, sub, h, ConsumerOptions{MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond, Saturated: saturated.Load})

	select {
	case <-h.done:
		t.Fatal("delivered while ingest was saturated")
	case <-time.After(50 * time.Millisecond):
	}

	saturated.Store(false)
	waitDone(t, h.done)
}

func TestConsumeDropsOldestPastMaxBacklog(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("bounded")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut})
	}

	h := newRecordingHandler(2, 0)
	runConsumer(t, sub, h, ConsumerOptions{MaxBacklog: 2})
	waitDone(t, h.done)

	h.mu.Lock()
	keys := []string{h.delivered[0].Key, h.delivered[1].Key}
	h.mu.Unlock()
	if keys[0] != "d" || keys[1] != "e" {
		t.Fatalf("delivered %v, want the two newest", keys)
	}

	st, err := sub.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Dropped != 3 {
		t.Fatalf("Dropped=%d want 3", st.Dropped)
	}
}

func TestConsumeStopsOnCancelWhileIdle(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("idle")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	cancel := runConsumer(t, sub, newRecordingHandler(1, 0), ConsumerOptions{})
	cancel()
}

func TestBackoffDoublesUpToTheCap(t *testing.T) {
	opts := ConsumerOptions{MinBackoff: time.Second, MaxBackoff: 5 * time.Second}.withDefaults()

	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{attempt: 0, want: time.Second},
		{attempt: 1, want: 2 * time.Second},
		{attempt: 2, want: 4 * time.Second},
		{attempt: 3, want: 5 * time.Second},
		{attempt: 50, want: 5 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.want.String(), func(t *testing.T) {
			if got := opts.backoff(tt.attempt); got != tt.want {
				t.Fatalf("backoff(%d)=%v want %v", tt.attempt, got, tt.want)
			}
		})
	}
}

func waitForStatus(t *testing.T, sub *Subscription, done func(ConsumerStatus) bool) ConsumerStatus {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := sub.Status()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if done(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never settled: %+v", st)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestConsumeDropsRejectedRecordsAndMovesOn(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("rejecting")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	var last uint64
	for _, k := range []string{"a", "b", "c"} {
		last = appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut})
	}

	h := newRecordingHandler(2, 0)
	rejecting := HandlerFunc(func(ctx context.Context, rec Record) error {
		if rec.Key == "a" {
			return fmt.Errorf("%w: target answered 404", ErrDrop)
		}
		return h.Deliver(ctx, rec)
	})
	runConsumer(t, sub, rejecting, ConsumerOptions{MinBackoff: time.Hour})
	waitDone(t, h.done)

	st := waitForStatus(t, sub, func(st ConsumerStatus) bool { return st.Cursor == last })
	if st.Delivered != 2 || st.Dropped != 1 || !strings.Contains(st.LastError, "404") {
		t.Fatalf("status=%+v want 2 delivered, 1 dropped and the rejection recorded", st)
	}
}

func TestConsumeEnforcesMaxBacklogWhileRetrying(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("outage")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	appendRecord(t, o, Record{Bucket: "b", Key: "a", Name: ObjectCreatedPut})

	var healthy atomic.Bool
	attempted := make(chan struct{}, 1)
	h := newRecordingHandler(2, 0)
	flaky := HandlerFunc(func(ctx context.Context, rec Record) error {
		if !healthy.Load() {
			select {
			case attempted <- struct{}{}:
			default:
			}
			return errors.New("target unavailable")
		}
		return h.Deliver(ctx, rec)
	})
	runConsumer(t, sub, flaky, ConsumerOptions{MaxBacklog: 2, MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond})
	waitDone(t, attempted)

	for _, k := range []string{"b", "c", "d", "e", "f"} {
		appendRecord(t, o, Record{Bucket: "b", Key: k, Name: ObjectCreatedPut})
	}

	st := waitForStatus(t, sub, func(st ConsumerStatus) bool { return st.Backlog <= 2 && st.Dropped >= 4 })
	if st.Dropped != 4 {
		t.Fatalf("Dropped=%d want 4", st.Dropped)
	}

	healthy.Store(true)
	waitDone(t, h.done)

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.delivered[0].Key != "e" || h.delivered[1].Key != "f" {
		t.Fatalf("delivered %s,%s want the two newest", h.delivered[0].Key, h.delivered[1].Key)
	}
}

func TestTrimDoesNotCountDeliveredUnackedRecordsAsDropped(t *testing.T) {
	o := openTestOutbox(t)
	sub, err := o.Subscribe("exact")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	appendRecord(t, o, Record{Bucket: "a", Key: "a1", Name: ObjectCreatedPut})
	appendRecord(t, o, Record{Bucket: "b", Key: "b1", Name: ObjectCreatedPut})

	h := newRecordingHandler(4, 0)
	entered := make(chan struct{})
	release := make(chan struct{})
	held := HandlerFunc(func(ctx context.Context, rec Record) error {
		if rec.Key == "b1" {
			close(entered)
			<-release
		}
		return h.Deliver(ctx, rec)
	})
	runConsumer(t, sub, held, ConsumerOptions{Concurrency: 2, MinBackoff: time.Hour})
	waitDone(t, entered)
	waitForStatus(t, sub, func(st ConsumerStatus) bool { return st.Delivered == 1 })

	for _, k := range []string{"c", "d", "e", "f"} {
		appendRecord(t, o, Record{Bucket: "c", Key: k, Name: ObjectCreatedPut})
	}

	dropped, err := sub.trimBacklog(2)
	if err != nil {
		t.Fatalf("trimBacklog: %v", err)
	}
	if dropped != 2 {
		t.Fatalf("trim dropped %d, want 2: a1 was delivered and b1 is being delivered", dropped)
	}

	close(release)
	waitDone(t, h.done)

	st := waitForStatus(t, sub, func(st ConsumerStatus) bool { return st.Backlog == 0 })
	if st.Dropped != 2 || st.Delivered != 4 {
		t.Fatalf("status=%+v want 2 dropped and 4 delivered", st)
	}
}
