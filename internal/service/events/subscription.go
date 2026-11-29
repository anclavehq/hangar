package events

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type Subscription struct {
	outbox *Outbox
	name   string
	cursor uint64
	claims map[uint64]struct{}

	trimMu sync.Mutex

	statusMu sync.Mutex
	status   deliveryStatus
}

type deliveryStatus struct {
	delivered   uint64
	dropped     uint64
	lastError   string
	lastErrorAt time.Time
}

type ConsumerStatus struct {
	Name          string
	Cursor        uint64
	Backlog       uint64
	OldestPending time.Time
	Delivered     uint64
	Dropped       uint64
	LastError     string
	LastErrorAt   time.Time
}

func (s *Subscription) Name() string {
	return s.name
}

func (s *Subscription) Next(ctx context.Context, limit int) ([]Record, error) {
	o := s.outbox
	for {
		o.mu.Lock()
		visible := o.visibleLocked()
		cursor := s.cursor
		wake := o.wake
		o.mu.Unlock()

		if visible > cursor {
			records, err := o.read(cursor, visible, limit)
			if err != nil {
				return nil, fmt.Errorf("read outbox for %s: %w", s.name, err)
			}
			if len(records) > 0 {
				return records, nil
			}
			if err := s.Ack(visible); err != nil {
				return nil, err
			}
			continue
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wake:
		}
	}
}

func (s *Subscription) Ack(seq uint64) error {
	o := s.outbox

	o.mu.Lock()
	if seq <= s.cursor {
		o.mu.Unlock()
		return nil
	}
	o.mu.Unlock()

	if err := o.db.Put(cursorKey(s.name), encodeSequence(seq)); err != nil {
		return fmt.Errorf("persist outbox cursor %s at %d: %w", s.name, seq, err)
	}

	o.mu.Lock()
	s.cursor = max(s.cursor, seq)
	lowest := o.minCursorLocked()
	o.mu.Unlock()

	return o.prune(lowest)
}

func (s *Subscription) passed(seq uint64) bool {
	s.outbox.mu.Lock()
	defer s.outbox.mu.Unlock()
	return seq <= s.cursor
}

// claim marks a record as taken by a delivery, so a backlog trim that passes over it before the
// batch is acked does not count it as dropped. It fails when a trim already passed the record.
func (s *Subscription) claim(seq uint64) bool {
	s.outbox.mu.Lock()
	defer s.outbox.mu.Unlock()

	if seq <= s.cursor {
		return false
	}
	if s.claims == nil {
		s.claims = map[uint64]struct{}{}
	}
	s.claims[seq] = struct{}{}
	return true
}

func (s *Subscription) releaseClaims(upTo uint64) uint64 {
	s.outbox.mu.Lock()
	defer s.outbox.mu.Unlock()

	var released uint64
	for seq := range s.claims {
		if seq <= upTo {
			delete(s.claims, seq)
			released++
		}
	}
	return released
}

func (s *Subscription) trimBacklog(limit uint64) (uint64, error) {
	s.trimMu.Lock()
	defer s.trimMu.Unlock()

	o := s.outbox

	o.mu.Lock()
	visible := o.visibleLocked()
	cursor := s.cursor
	o.mu.Unlock()

	if visible <= cursor || visible-cursor <= limit {
		return 0, nil
	}

	skipTo := visible - limit
	if err := s.Ack(skipTo); err != nil {
		return 0, err
	}

	dropped := skipTo - cursor - s.releaseClaims(skipTo)
	s.statusMu.Lock()
	s.status.dropped += dropped
	s.statusMu.Unlock()
	return dropped, nil
}

func (s *Subscription) recordSuccess() {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status.delivered++
}

func (s *Subscription) recordFailure(err error) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status.lastError = err.Error()
	s.status.lastErrorAt = time.Now()
}

func (s *Subscription) recordAbandoned() {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status.dropped++
}

func (s *Subscription) recordDrop(err error) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status.dropped++
	s.status.lastError = err.Error()
	s.status.lastErrorAt = time.Now()
}

func (s *Subscription) Status() (ConsumerStatus, error) {
	o := s.outbox

	o.mu.Lock()
	visible := o.visibleLocked()
	cursor := s.cursor
	o.mu.Unlock()

	s.statusMu.Lock()
	st := ConsumerStatus{
		Name:        s.name,
		Cursor:      cursor,
		Delivered:   s.status.delivered,
		Dropped:     s.status.dropped,
		LastError:   s.status.lastError,
		LastErrorAt: s.status.lastErrorAt,
	}
	s.statusMu.Unlock()

	if visible <= cursor {
		return st, nil
	}
	st.Backlog = visible - cursor

	oldest, err := o.read(cursor, visible, 1)
	if err != nil {
		return st, fmt.Errorf("status of %s: %w", s.name, err)
	}
	if len(oldest) > 0 {
		st.OldestPending = time.UnixMilli(oldest[0].TimeMilli)
	}
	return st, nil
}
