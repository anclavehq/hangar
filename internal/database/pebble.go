package database

import (
	"fmt"
	"sync/atomic"

	"github.com/cockroachdb/pebble"
	"github.com/cockroachdb/pebble/bloom"
	"github.com/cockroachdb/pebble/vfs"

	"github.com/sowahq/hangar/internal/memlimit"
)

type nopLogger struct{}

func (nopLogger) Fatalf(format string, args ...interface{}) {}
func (nopLogger) Infof(format string, args ...interface{})  {}

type WriteHook interface {
	OnPut(key, value []byte)
	OnDelete(key []byte)
}

type PebbleDB struct {
	db        *pebble.DB
	writeOpts *pebble.WriteOptions
	stalls    *writeStallMonitor
	gate      *closeGate

	hook atomic.Pointer[WriteHook]
}

func (p *PebbleDB) SetHook(h WriteHook) {
	p.hook.Store(&h)
}

func (p *PebbleDB) ClearHook() {
	p.hook.Store(nil)
}

func (p *PebbleDB) currentHook() WriteHook {
	h := p.hook.Load()
	if h == nil {
		return nil
	}
	return *h
}

func NewPebbleDB(path string) (*PebbleDB, error) {
	return NewPebbleDBWithSync(path, true)
}

const (
	maxBlockCacheBytes = 64 << 20
	minBlockCacheBytes = 8 << 20
	blockCachePct      = 1
	bloomBitsPerKey    = 10
	pebbleLevelCount   = 7

	l0StopWritesSublevels = 32

	storeFormat = pebble.FormatPrePebblev1MarkedCompacted
)

func blockCacheSize(memoryLimit int64) int64 {
	if !memlimit.IsLimited(memoryLimit) {
		return maxBlockCacheBytes
	}
	return min(max(memoryLimit/100*blockCachePct, minBlockCacheBytes), maxBlockCacheBytes)
}

func pebbleLevelOptions() []pebble.LevelOptions {
	levels := make([]pebble.LevelOptions, pebbleLevelCount)
	for i := range levels {
		levels[i].FilterPolicy = bloom.FilterPolicy(bloomBitsPerKey)
	}
	return levels
}

func NewPebbleDBWithSync(path string, syncWrites bool) (*PebbleDB, error) {
	cache := pebble.NewCache(blockCacheSize(memlimit.Effective()))
	defer cache.Unref()

	stalls := newWriteStallMonitor()
	listener := stalls.eventListener()

	db, err := pebble.Open(path, &pebble.Options{
		Logger:                nopLogger{},
		Cache:                 cache,
		Levels:                pebbleLevelOptions(),
		EventListener:         &listener,
		FormatMajorVersion:    storeFormat,
		FS:                    vfs.Default,
		L0StopWritesThreshold: l0StopWritesSublevels,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open pebble db: %w", err)
	}
	opts := pebble.Sync
	if !syncWrites {
		opts = pebble.NoSync
	}
	return &PebbleDB{db: db, writeOpts: opts, stalls: stalls, gate: newCloseGate()}, nil
}

func (p *PebbleDB) WriteStallStats() WriteStallStats {
	return p.stalls.snapshot()
}

func (p *PebbleDB) Get(key []byte) ([]byte, error) {
	slot, err := p.gate.enter("get")
	if err != nil {
		return nil, err
	}
	defer p.gate.leave(slot)

	val, closer, err := p.db.Get(key)
	if err != nil {
		return nil, err
	}
	defer closer.Close()

	result := make([]byte, len(val))
	copy(result, val)
	return result, nil
}

func (p *PebbleDB) View(key []byte, fn func(value []byte) error) error {
	slot, err := p.gate.enter("view")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	val, closer, err := p.db.Get(key)
	if err != nil {
		return err
	}
	defer closer.Close()

	return fn(val)
}

func (p *PebbleDB) Put(key, value []byte) error {
	slot, err := p.gate.enter("put")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	if err := p.db.Set(key, value, p.writeOpts); err != nil {
		return err
	}
	invalidateCachedRecord(key)

	if hook := p.currentHook(); hook != nil {
		hook.OnPut(key, value)
	}
	return nil
}

func (p *PebbleDB) PutSilent(key, value []byte) error {
	slot, err := p.gate.enter("put")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	if err := p.db.Set(key, value, p.writeOpts); err != nil {
		return err
	}
	invalidateCachedRecord(key)
	return nil
}

func (p *PebbleDB) Delete(key []byte) error {
	slot, err := p.gate.enter("delete")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	if err := p.db.Delete(key, p.writeOpts); err != nil {
		return err
	}
	invalidateCachedRecord(key)

	if hook := p.currentHook(); hook != nil {
		hook.OnDelete(key)
	}
	return nil
}

func (p *PebbleDB) DeleteSilent(key []byte) error {
	slot, err := p.gate.enter("delete")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	if err := p.db.Delete(key, p.writeOpts); err != nil {
		return err
	}
	invalidateCachedRecord(key)
	return nil
}

func (p *PebbleDB) Exist(key []byte) (bool, error) {
	slot, err := p.gate.enter("exist")
	if err != nil {
		return false, err
	}
	defer p.gate.leave(slot)

	_, closer, err := p.db.Get(key)
	if err != nil {
		if err == pebble.ErrNotFound {
			return false, nil
		}
		return false, err
	}
	defer closer.Close()

	return true, nil
}

func (p *PebbleDB) DeleteBatch(keys [][]byte) error {
	if len(keys) == 0 {
		return nil
	}

	slot, err := p.gate.enter("delete batch")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	batch := p.db.NewBatch()
	defer batch.Close()

	for _, k := range keys {
		if err := batch.Delete(k, nil); err != nil {
			return err
		}
	}
	if err := batch.Commit(p.writeOpts); err != nil {
		return err
	}

	for _, k := range keys {
		invalidateCachedRecord(k)
	}
	return nil
}

func (p *PebbleDB) DeleteRange(start, end []byte) error {
	slot, err := p.gate.enter("delete range")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	return p.db.DeleteRange(start, end, p.writeOpts)
}

type BatchOp struct {
	Key    []byte
	Value  []byte
	Delete bool
}

func (p *PebbleDB) ApplyBatch(ops []BatchOp) error {
	if len(ops) == 0 {
		return nil
	}

	slot, err := p.gate.enter("apply batch")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	batch := p.db.NewBatch()
	defer batch.Close()

	for _, op := range ops {
		var err error
		if op.Delete {
			err = batch.Delete(op.Key, nil)
		} else {
			err = batch.Set(op.Key, op.Value, nil)
		}
		if err != nil {
			return err
		}
	}

	if err := batch.Commit(p.writeOpts); err != nil {
		return err
	}

	for _, op := range ops {
		invalidateCachedRecord(op.Key)
	}

	hook := p.currentHook()
	if hook == nil {
		return nil
	}

	for _, op := range ops {
		if op.Delete {
			hook.OnDelete(op.Key)
			continue
		}
		hook.OnPut(op.Key, op.Value)
	}
	return nil
}

type Snapshot struct {
	snap *pebble.Snapshot
	hold gateHold
}

func (p *PebbleDB) NewSnapshot() (*Snapshot, error) {
	slot, err := p.gate.enter("new snapshot")
	if err != nil {
		return nil, err
	}
	return &Snapshot{snap: p.db.NewSnapshot(), hold: gateHold{gate: p.gate, slot: slot}}, nil
}

func (s *Snapshot) NewIteratorWithPrefix(prefix []byte) (*Iterator, error) {
	gate := s.hold.gate
	slot, err := gate.enter("new snapshot iterator")
	if err != nil {
		return nil, err
	}

	it, err := s.snap.NewIter(prefixBounds(prefix))
	if err != nil {
		gate.leave(slot)
		return nil, err
	}
	return &Iterator{Iterator: it, hold: gateHold{gate: gate, slot: slot}}, nil
}

func (s *Snapshot) Close() error {
	defer s.hold.release()
	return s.snap.Close()
}

type Iterator struct {
	*pebble.Iterator
	hold gateHold
}

func (it *Iterator) Close() error {
	defer it.hold.release()
	return it.Iterator.Close()
}

func (p *PebbleDB) Close() error {
	if !p.gate.shut() {
		return nil
	}
	return p.db.Close()
}

func (p *PebbleDB) Checkpoint(dest string) error {
	slot, err := p.gate.enter("checkpoint")
	if err != nil {
		return err
	}
	defer p.gate.leave(slot)

	return p.db.Checkpoint(dest, pebble.WithFlushedWAL())
}

func (p *PebbleDB) NewIteratorWithPrefix(prefix []byte) (*Iterator, error) {
	slot, err := p.gate.enter("new iterator")
	if err != nil {
		return nil, err
	}

	it, err := p.db.NewIter(prefixBounds(prefix))
	if err != nil {
		p.gate.leave(slot)
		return nil, err
	}
	return &Iterator{Iterator: it, hold: gateHold{gate: p.gate, slot: slot}}, nil
}

func prefixBounds(prefix []byte) *pebble.IterOptions {
	return &pebble.IterOptions{
		LowerBound: prefix,
		UpperBound: keyUpperBound(prefix),
	}
}

func keyUpperBound(prefix []byte) []byte {
	end := make([]byte, len(prefix))
	copy(end, prefix)
	for i := len(end) - 1; i >= 0; i-- {
		end[i]++
		if end[i] != 0 {
			return end[:i+1]
		}
	}
	return nil
}
