package replication

import (
	"context"
	"sync"
	"time"
)

const (
	giveUpAttempts = 5
	probeTimeout   = 5 * time.Second
)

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

type retryVerdict int

const (
	keepRetrying retryVerdict = iota
	leaveToHeal
	probeTarget
)

// retryTracker tells a target that keeps failing one change from a target that is down: the
// stream gives up on a change only when the target proved alive, by accepting another send or
// answering a probe, after the change first failed and before its last attempt started. An outage
// keeps every change queued in order.
type retryTracker struct {
	mu         sync.Mutex
	limit      int
	probeEvery time.Duration
	aliveAt    time.Time
	probedAt   time.Time
	failing    map[uint64]failingRecord
}

func (r *retryTracker) succeeded(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aliveAt = now
}

func (r *retryTracker) settled(seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.failing, seq)
}

func (r *retryTracker) failed(seq uint64, started, now time.Time) retryVerdict {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.failing[seq]
	if !ok {
		r.makeRoomLocked()
		rec.firstFailure = now
	}
	rec.attempts++
	rec.lastFailure = now
	r.failing[seq] = rec

	switch {
	case rec.attempts < giveUpAttempts:
		return keepRetrying
	case r.aliveAt.After(rec.firstFailure) && r.aliveAt.Before(started):
		delete(r.failing, seq)
		return leaveToHeal
	case r.aliveAt.After(started), now.Sub(r.probedAt) < r.probeEvery:
		return keepRetrying
	default:
		r.probedAt = now
		return probeTarget
	}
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
	r.aliveAt, r.probedAt = time.Time{}, time.Time{}
}

func (st *stream) giveUp(ctx context.Context, seq uint64, started time.Time) bool {
	switch st.retries.failed(seq, started, time.Now()) {
	case leaveToHeal:
		return true
	case probeTarget:
		if st.targetAnswers(ctx) {
			st.retries.succeeded(time.Now())
		}
	}
	return false
}

func (st *stream) targetAnswers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return st.conn().headBucket(ctx) == nil
}
