package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

var ErrConsumerExists = errors.New("outbox consumer already subscribed")

type Outbox struct {
	db *database.PebbleDB

	mu       sync.Mutex
	last     uint64
	inflight map[uint64]struct{}
	subs     map[string]*Subscription
	wake     chan struct{}

	pruneMu sync.Mutex
	pruned  uint64
}

func Open(db *database.PebbleDB) (*Outbox, error) {
	if db == nil {
		return nil, errors.New("open outbox: database not initialized")
	}

	last, err := recoverHighWater(db)
	if err != nil {
		return nil, err
	}

	return &Outbox{
		db:       db,
		last:     last,
		inflight: map[uint64]struct{}{},
		subs:     map[string]*Subscription{},
		wake:     make(chan struct{}),
	}, nil
}

func recoverHighWater(db *database.PebbleDB) (uint64, error) {
	var last uint64

	raw, err := db.Get([]byte(highWaterKey))
	switch {
	case err == nil:
		if last, err = decodeSequence(raw); err != nil {
			return 0, fmt.Errorf("read outbox high-water mark: %w", err)
		}
	case !errors.Is(err, pebble.ErrNotFound):
		return 0, fmt.Errorf("read outbox high-water mark: %w", err)
	}

	newest, err := newestRecordSequence(db)
	if err != nil {
		return 0, err
	}

	cursors, err := readCursors(db)
	if err != nil {
		return 0, err
	}

	last = max(last, newest)
	for _, c := range cursors {
		last = max(last, c)
	}
	return last, nil
}

func newestRecordSequence(db *database.PebbleDB) (uint64, error) {
	it, err := db.NewIteratorWithPrefix([]byte(recordKeyPrefix))
	if err != nil {
		return 0, fmt.Errorf("scan outbox records: %w", err)
	}
	defer it.Close()

	if !it.Last() {
		return 0, nil
	}
	return sequenceFromRecordKey(it.Key())
}

func readCursors(db *database.PebbleDB) (map[string]uint64, error) {
	it, err := db.NewIteratorWithPrefix([]byte(cursorKeyPrefix))
	if err != nil {
		return nil, fmt.Errorf("scan outbox cursors: %w", err)
	}
	defer it.Close()

	cursors := map[string]uint64{}
	for it.First(); it.Valid(); it.Next() {
		name := string(it.Key()[len(cursorKeyPrefix):])
		seq, err := decodeSequence(it.Value())
		if err != nil {
			return nil, fmt.Errorf("read outbox cursor %q: %w", name, err)
		}
		cursors[name] = seq
	}
	return cursors, nil
}

func (o *Outbox) RetainConsumers(names []string) error {
	cursors, err := readCursors(o.db)
	if err != nil {
		return err
	}

	for name := range cursors {
		if slices.Contains(names, name) {
			continue
		}
		if err := o.db.Delete(cursorKey(name)); err != nil {
			return fmt.Errorf("drop outbox cursor %q: %w", name, err)
		}
	}
	return nil
}

func (o *Outbox) Subscribe(name string) (*Subscription, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if _, ok := o.subs[name]; ok {
		return nil, fmt.Errorf("%w: %s", ErrConsumerExists, name)
	}

	cursor := o.last
	raw, err := o.db.Get(cursorKey(name))
	switch {
	case err == nil:
		if cursor, err = decodeSequence(raw); err != nil {
			return nil, fmt.Errorf("read outbox cursor %q: %w", name, err)
		}
	case errors.Is(err, pebble.ErrNotFound):
		if err := o.db.Put(cursorKey(name), encodeSequence(cursor)); err != nil {
			return nil, fmt.Errorf("create outbox cursor %q: %w", name, err)
		}
	default:
		return nil, fmt.Errorf("read outbox cursor %q: %w", name, err)
	}

	sub := &Subscription{outbox: o, name: name, cursor: cursor}
	o.subs[name] = sub
	return sub, nil
}

func (o *Outbox) Unsubscribe(name string) error {
	o.mu.Lock()
	delete(o.subs, name)
	lowest := o.minCursorLocked()
	o.mu.Unlock()

	if err := o.db.Delete(cursorKey(name)); err != nil {
		return fmt.Errorf("drop outbox cursor %q: %w", name, err)
	}
	return o.prune(lowest)
}

func (o *Outbox) HasConsumers() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.subs) > 0
}

type Pending struct {
	outbox *Outbox
	seq    uint64
	ops    []database.BatchOp
}

func (o *Outbox) Prepare(rec Record) (*Pending, error) {
	o.mu.Lock()
	if len(o.subs) == 0 {
		o.mu.Unlock()
		return nil, nil
	}
	o.last++
	seq := o.last
	o.inflight[seq] = struct{}{}
	o.mu.Unlock()

	rec.Sequence = seq
	raw, err := json.Marshal(rec)
	if err != nil {
		o.release(seq)
		return nil, fmt.Errorf("encode outbox record for %s/%s: %w", rec.Bucket, rec.Key, err)
	}

	return &Pending{
		outbox: o,
		seq:    seq,
		ops: []database.BatchOp{
			{Key: recordKey(seq), Value: raw},
			{Key: []byte(highWaterKey), Value: encodeSequence(seq)},
		},
	}, nil
}

func (p *Pending) Ops() []database.BatchOp {
	if p == nil {
		return nil
	}
	return p.ops
}

func (p *Pending) Release() {
	if p == nil {
		return
	}
	p.outbox.release(p.seq)
}

func (o *Outbox) release(seq uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()

	delete(o.inflight, seq)
	close(o.wake)
	o.wake = make(chan struct{})
}

func (o *Outbox) visibleLocked() uint64 {
	if len(o.inflight) == 0 {
		return o.last
	}

	lowest := o.last
	for seq := range o.inflight {
		lowest = min(lowest, seq)
	}
	return lowest - 1
}

func (o *Outbox) minCursorLocked() uint64 {
	lowest := o.last
	for _, s := range o.subs {
		lowest = min(lowest, s.cursor)
	}
	return lowest
}

func (o *Outbox) prune(upTo uint64) error {
	o.pruneMu.Lock()
	defer o.pruneMu.Unlock()

	if upTo <= o.pruned {
		return nil
	}

	if err := o.db.DeleteRange(recordKey(o.pruned), recordKey(upTo+1)); err != nil {
		return fmt.Errorf("prune outbox records up to %d: %w", upTo, err)
	}
	o.pruned = upTo
	return nil
}

func (o *Outbox) read(after, upTo uint64, limit int) ([]Record, error) {
	it, err := o.db.NewIteratorWithPrefix([]byte(recordKeyPrefix))
	if err != nil {
		return nil, fmt.Errorf("open outbox iterator: %w", err)
	}
	defer it.Close()

	var records []Record
	for it.SeekGE(recordKey(after + 1)); it.Valid() && len(records) < limit; it.Next() {
		seq, err := sequenceFromRecordKey(it.Key())
		if err != nil {
			return nil, err
		}
		if seq > upTo {
			break
		}

		rec, err := decodeRecord(it.Value())
		if err != nil {
			return nil, fmt.Errorf("outbox record %d: %w", seq, err)
		}
		records = append(records, rec)
	}
	return records, nil
}

var defaultOutbox atomic.Pointer[Outbox]

func Install(o *Outbox) {
	defaultOutbox.Store(o)
}

func Default() *Outbox {
	return defaultOutbox.Load()
}

func Prepare(rec Record) (*Pending, error) {
	o := Default()
	if o == nil {
		return nil, nil
	}
	return o.Prepare(rec)
}
