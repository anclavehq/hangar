package database

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/cockroachdb/pebble"
	"github.com/cockroachdb/pebble/bloom"
	"github.com/cockroachdb/pebble/vfs"

	"github.com/anclavehq/hangar/internal/memlimit"
)

type nopLogger struct{}

func (nopLogger) Fatalf(format string, args ...interface{}) {}
func (nopLogger) Infof(format string, args ...interface{})  {}

// WriteHook extends every hooked write with the records that must commit in the same batch. The
// finish function Augment returns runs once the commit is decided, with its error.
type WriteHook interface {
	Augment(ops []BatchOp) (augmented []BatchOp, finish func(err error), err error)
	CheckRange(start, end []byte) error
}

type metaCopy struct {
	db     *pebble.DB
	gate   *closeGate
	stalls *writeStallMonitor
}

func (c *metaCopy) close() error {
	if !c.gate.shut() {
		return nil
	}
	return c.db.Close()
}

type PebbleDB struct {
	primary   atomic.Pointer[metaCopy]
	writeOpts *pebble.WriteOptions
	mirror    *mirror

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

	minMemTableBytes     = 4 << 20
	maxMemTableBytes     = 32 << 20
	memTableLimitDivisor = 16

	storeFormat = pebble.FormatPrePebblev1MarkedCompacted
)

func blockCacheSize(memoryLimit int64) int64 {
	if !memlimit.IsLimited(memoryLimit) {
		return maxBlockCacheBytes
	}
	return min(max(memoryLimit/100*blockCachePct, minBlockCacheBytes), maxBlockCacheBytes)
}

func memTableSize(memoryLimit int64, copies int) uint64 {
	if !memlimit.IsLimited(memoryLimit) {
		return maxMemTableBytes
	}
	perCopy := memoryLimit / memTableLimitDivisor / int64(max(copies, 1))
	return uint64(min(max(perCopy, minMemTableBytes), maxMemTableBytes))
}

type copyMemory struct {
	cacheBytes    int64
	memTableBytes uint64
}

func copyMemoryFor(copies int) copyMemory {
	limit := memlimit.Effective()
	return copyMemory{cacheBytes: blockCacheSize(limit), memTableBytes: memTableSize(limit, copies)}
}

func pebbleLevelOptions() []pebble.LevelOptions {
	levels := make([]pebble.LevelOptions, pebbleLevelCount)
	for i := range levels {
		levels[i].FilterPolicy = bloom.FilterPolicy(bloomBitsPerKey)
	}
	return levels
}

func writeOptions(syncWrites bool) *pebble.WriteOptions {
	if syncWrites {
		return pebble.Sync
	}
	return pebble.NoSync
}

func openCopy(path string, memory copyMemory) (*metaCopy, error) {
	cache := pebble.NewCache(memory.cacheBytes)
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
		MemTableSize:          memory.memTableBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open pebble db: %w", err)
	}
	return &metaCopy{db: db, gate: newCloseGate(), stalls: stalls}, nil
}

func NewPebbleDBWithSync(path string, syncWrites bool) (*PebbleDB, error) {
	c, err := openCopy(path, copyMemoryFor(1))
	if err != nil {
		return nil, err
	}

	p := &PebbleDB{writeOpts: writeOptions(syncWrites)}
	p.primary.Store(c)
	return p, nil
}

func (p *PebbleDB) WriteStallStats() WriteStallStats {
	if p.mirror != nil {
		return p.mirror.writeStallStats()
	}
	if c := p.primary.Load(); c != nil {
		return c.stalls.snapshot()
	}
	return WriteStallStats{}
}

// enter pins the copy that serves reads. A mirror copy retired while the read started is skipped:
// the next primary is published before the retired copy closes.
func (p *PebbleDB) enter(op string) (*metaCopy, *gateSlot, error) {
	for {
		c := p.primary.Load()
		if c == nil {
			return nil, nil, fmt.Errorf("%s: %w", op, ErrNoMetadataCopy)
		}

		slot, err := c.gate.enter(op)
		if err == nil {
			return c, slot, nil
		}
		if p.mirror == nil || p.mirror.closed.Load() || p.primary.Load() == c {
			return nil, nil, err
		}
	}
}

// read runs fn on the primary copy. With a mirror, a copy that fails the read is retired and the
// read is tried once more on the next copy.
func (p *PebbleDB) read(op string, fn func(db *pebble.DB) error) error {
	c, slot, err := p.enter(op)
	if err != nil {
		return err
	}

	err = fn(c.db)
	c.gate.leave(slot)
	if p.mirror == nil || !p.mirror.failedRead(c, err) {
		return err
	}

	c, slot, err = p.enter(op)
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)
	return fn(c.db)
}

func (p *PebbleDB) Get(key []byte) ([]byte, error) {
	var result []byte
	err := p.read("get", func(db *pebble.DB) error {
		val, closer, err := db.Get(key)
		if err != nil {
			return err
		}
		defer closer.Close()

		result = make([]byte, len(val))
		copy(result, val)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (p *PebbleDB) View(key []byte, fn func(value []byte) error) error {
	var fnErr error
	err := p.read("view", func(db *pebble.DB) error {
		val, closer, err := db.Get(key)
		if err != nil {
			return err
		}
		defer closer.Close()

		fnErr = fn(val)
		return nil
	})
	if err != nil {
		return err
	}
	return fnErr
}

func (p *PebbleDB) Exist(key []byte) (bool, error) {
	found := false
	err := p.read("exist", func(db *pebble.DB) error {
		_, closer, err := db.Get(key)
		if errors.Is(err, pebble.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return closer.Close()
	})
	return found, err
}

func (p *PebbleDB) set(op string, key, value []byte) error {
	if p.mirror != nil {
		return p.mirror.commit(op, []BatchOp{{Key: key, Value: value}}, nil)
	}

	c, slot, err := p.enter(op)
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)

	return c.db.Set(key, value, p.writeOpts)
}

func (p *PebbleDB) delete(op string, key []byte) error {
	if p.mirror != nil {
		return p.mirror.commit(op, []BatchOp{{Key: key, Delete: true}}, nil)
	}

	c, slot, err := p.enter(op)
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)

	return c.db.Delete(key, p.writeOpts)
}

func (p *PebbleDB) commitHooked(op string, hook WriteHook, ops []BatchOp) error {
	augmented, finish, err := hook.Augment(ops)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}

	err = p.commitOps(op, augmented, nil)
	if finish != nil {
		finish(err)
	}
	if err != nil {
		return err
	}

	for _, write := range ops {
		invalidateCachedRecord(write.Key)
	}
	return nil
}

func (p *PebbleDB) Put(key, value []byte) error {
	if hook := p.currentHook(); hook != nil {
		return p.commitHooked("put", hook, []BatchOp{{Key: key, Value: value}})
	}

	if err := p.set("put", key, value); err != nil {
		return err
	}
	invalidateCachedRecord(key)
	return nil
}

func (p *PebbleDB) PutSilent(key, value []byte) error {
	if err := p.set("put", key, value); err != nil {
		return err
	}
	invalidateCachedRecord(key)
	return nil
}

func (p *PebbleDB) Delete(key []byte) error {
	if hook := p.currentHook(); hook != nil {
		return p.commitHooked("delete", hook, []BatchOp{{Key: key, Delete: true}})
	}

	if err := p.delete("delete", key); err != nil {
		return err
	}
	invalidateCachedRecord(key)
	return nil
}

func (p *PebbleDB) DeleteSilent(key []byte) error {
	if err := p.delete("delete", key); err != nil {
		return err
	}
	invalidateCachedRecord(key)
	return nil
}

func (p *PebbleDB) DeleteBatch(keys [][]byte) error {
	if len(keys) == 0 {
		return nil
	}

	ops := make([]BatchOp, len(keys))
	for i, k := range keys {
		ops[i] = BatchOp{Key: k, Delete: true}
	}
	if hook := p.currentHook(); hook != nil {
		return p.commitHooked("delete batch", hook, ops)
	}

	if err := p.commitOps("delete batch", ops, nil); err != nil {
		return err
	}

	for _, k := range keys {
		invalidateCachedRecord(k)
	}
	return nil
}

func (p *PebbleDB) DeleteRange(start, end []byte) error {
	if hook := p.currentHook(); hook != nil {
		if err := hook.CheckRange(start, end); err != nil {
			return fmt.Errorf("delete range: %w", err)
		}
	}

	if p.mirror != nil {
		return p.mirror.commit("delete range", nil, []keyRange{{start: start, end: end}})
	}

	c, slot, err := p.enter("delete range")
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)

	return c.db.DeleteRange(start, end, p.writeOpts)
}

type BatchOp struct {
	Key    []byte
	Value  []byte
	Delete bool
}

type keyRange struct {
	start, end []byte
}

func encodeOps(batch *pebble.Batch, ops []BatchOp, ranges []keyRange) error {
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
	for _, r := range ranges {
		if err := batch.DeleteRange(r.start, r.end, nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *PebbleDB) commitOps(op string, ops []BatchOp, ranges []keyRange) error {
	if p.mirror != nil {
		return p.mirror.commit(op, ops, ranges)
	}

	c, slot, err := p.enter(op)
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)

	batch := c.db.NewBatch()
	defer batch.Close()

	if err := encodeOps(batch, ops, ranges); err != nil {
		return err
	}
	return batch.Commit(p.writeOpts)
}

func (p *PebbleDB) ApplyBatch(ops []BatchOp) error {
	if len(ops) == 0 {
		return nil
	}
	if hook := p.currentHook(); hook != nil {
		return p.commitHooked("apply batch", hook, ops)
	}

	return p.ApplyBatchSilent(ops)
}

// ApplyBatchSilent commits ops atomically without the write hook: replication applies writes that
// another node already logged.
func (p *PebbleDB) ApplyBatchSilent(ops []BatchOp) error {
	if len(ops) == 0 {
		return nil
	}

	if err := p.commitOps("apply batch", ops, nil); err != nil {
		return err
	}

	for _, op := range ops {
		invalidateCachedRecord(op.Key)
	}
	return nil
}

type Snapshot struct {
	snap *pebble.Snapshot
	hold gateHold
}

// SyncWAL makes every write committed so far durable, even when sync_writes is off.
func (p *PebbleDB) SyncWAL() error {
	if p.mirror != nil {
		return p.mirror.syncWAL()
	}

	c, slot, err := p.enter("sync wal")
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)

	return c.db.LogData(nil, pebble.Sync)
}

func (p *PebbleDB) NewSnapshot() (*Snapshot, error) {
	c, slot, err := p.enter("new snapshot")
	if err != nil {
		return nil, err
	}
	return &Snapshot{snap: c.db.NewSnapshot(), hold: gateHold{gate: c.gate, slot: slot}}, nil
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
	if p.mirror != nil {
		return p.mirror.close()
	}

	c := p.primary.Load()
	if c == nil {
		return nil
	}
	return c.close()
}

func (p *PebbleDB) Checkpoint(dest string) error {
	c, slot, err := p.enter("checkpoint")
	if err != nil {
		return err
	}
	defer c.gate.leave(slot)

	return c.db.Checkpoint(dest, pebble.WithFlushedWAL())
}

func (p *PebbleDB) NewIteratorWithPrefix(prefix []byte) (*Iterator, error) {
	c, slot, err := p.enter("new iterator")
	if err != nil {
		return nil, err
	}

	it, err := c.db.NewIter(prefixBounds(prefix))
	if err != nil {
		c.gate.leave(slot)
		return nil, err
	}
	return &Iterator{Iterator: it, hold: gateHold{gate: c.gate, slot: slot}}, nil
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
