package replication

import (
	"sync"
	"time"
)

const giveUpAttempts = 5

// recordedFailure is a transient send failure already recorded on the source, so the heal pass
// resends the change if the stream gives up on it.
type recordedFailure struct {
	cause error
}

func (e *recordedFailure) Error() string { return e.cause.Error() }

func (e *recordedFailure) Unwrap() error { return e.cause }

type failingRecord struct {
	firstFailure time.Time
	lastFailure  time.Time
	attempts     int
}

// retryTracker tells a target that keeps failing one change from a target that is down: the
// stream gives up on a change only once the target accepted another send after the change first
// failed, so an outage keeps every change queued in order.
type retryTracker struct {
	mu          sync.Mutex
	limit       int
	lastSuccess time.Time
	failing     map[uint64]failingRecord
}

func (r *retryTracker) succeeded(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastSuccess = now
}

func (r *retryTracker) settled(seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.failing, seq)
}

func (r *retryTracker) giveUp(seq uint64, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.failing[seq]
	if !ok {
		r.makeRoomLocked()
		rec.firstFailure = now
	}
	rec.attempts++
	rec.lastFailure = now

	if rec.attempts >= giveUpAttempts && r.lastSuccess.After(rec.firstFailure) {
		delete(r.failing, seq)
		return true
	}
	r.failing[seq] = rec
	return false
}

// makeRoomLocked bounds the map to one entry per delivery lane: a change the consumer stopped
// retrying without settling it, such as one trimmed from the backlog, is the stalest entry.
func (r *retryTracker) makeRoomLocked() {
	if r.failing == nil {
		r.failing = map[uint64]failingRecord{}
	}
	if len(r.failing) < max(r.limit, 1) {
		return
	}

	var stalest uint64
	var oldest time.Time
	for seq, rec := range r.failing {
		if oldest.IsZero() || rec.lastFailure.Before(oldest) {
			stalest, oldest = seq, rec.lastFailure
		}
	}
	delete(r.failing, stalest)
}

func (r *retryTracker) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing = nil
	r.lastSuccess = time.Time{}
}
