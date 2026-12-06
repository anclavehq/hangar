package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	usagePrefix      = "usage:"
	usageCompleteKey = "migration:usage-counters:complete"
	usageShardCount  = 256
	usageValueLen    = 16
)

var usageLocks [usageShardCount]sync.Mutex

type BucketUsage struct {
	Bytes   int64
	Objects int64
}

func (u BucketUsage) add(o BucketUsage) BucketUsage {
	return BucketUsage{Bytes: u.Bytes + o.Bytes, Objects: u.Objects + o.Objects}
}

func (u BucketUsage) sub(o BucketUsage) BucketUsage {
	return BucketUsage{Bytes: u.Bytes - o.Bytes, Objects: u.Objects - o.Objects}
}

func (u BucketUsage) isZero() bool {
	return u == BucketUsage{}
}

type pointerChange struct {
	key    string
	value  []byte
	remove bool
}

func (c pointerChange) usage() BucketUsage {
	if c.remove {
		return BucketUsage{}
	}
	return PointerUsage(c.value)
}

func usageShard(bucket, key string) int {
	h := fnv.New32a()
	h.Write([]byte(bucket))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return int(h.Sum32() % usageShardCount)
}

func usageBucketPrefix(bucket string) []byte {
	return []byte(usagePrefix + bucket + "/")
}

func usageShardKey(bucket string, shard int) []byte {
	return []byte(fmt.Sprintf("%s%s/%03d", usagePrefix, bucket, shard))
}

func encodeUsage(u BucketUsage) []byte {
	buf := make([]byte, usageValueLen)
	binary.BigEndian.PutUint64(buf[:8], uint64(u.Bytes))
	binary.BigEndian.PutUint64(buf[8:], uint64(u.Objects))
	return buf
}

func decodeUsage(raw []byte) (BucketUsage, error) {
	if len(raw) != usageValueLen {
		return BucketUsage{}, fmt.Errorf("usage counter has %d bytes, want %d", len(raw), usageValueLen)
	}
	return BucketUsage{
		Bytes:   int64(binary.BigEndian.Uint64(raw[:8])),
		Objects: int64(binary.BigEndian.Uint64(raw[8:])),
	}, nil
}

func PointerUsage(raw []byte) BucketUsage {
	if raw == nil {
		return BucketUsage{}
	}

	entry, err := DecodeListEntry(raw)
	if err != nil {
		return BucketUsage{}
	}
	return BucketUsage{Bytes: entry.Size, Objects: 1}
}

func usageTracked(bucket string) bool {
	return bucket != ""
}

func lockUsageShards(bucket string, changes []pointerChange) func() {
	shards := make([]int, 0, len(changes))
	for _, c := range changes {
		shards = append(shards, usageShard(bucket, c.key))
	}
	slices.Sort(shards)
	shards = slices.Compact(shards)

	for _, s := range shards {
		usageLocks[s].Lock()
	}
	return func() {
		for _, s := range shards {
			usageLocks[s].Unlock()
		}
	}
}

func lockAllUsageShards() func() {
	for i := range usageLocks {
		usageLocks[i].Lock()
	}
	return func() {
		for i := range usageLocks {
			usageLocks[i].Unlock()
		}
	}
}

func applyPointerChanges(db *database.PebbleDB, bucket string, changes []pointerChange, ops []database.BatchOp) error {
	unlock := lockUsageShards(bucket, changes)
	defer unlock()

	return applyLockedPointerChanges(db, bucket, changes, ops)
}

func deletePointer(db *database.PebbleDB, bucket, key string) ([]byte, error) {
	changes := []pointerChange{{key: key, remove: true}}

	unlock := lockUsageShards(bucket, changes)
	defer unlock()

	previous, err := readPointer(db, bucket, key)
	if err != nil {
		return nil, err
	}
	if previous == nil {
		return nil, pebble.ErrNotFound
	}

	if err := applyLockedPointerChanges(db, bucket, changes, nil); err != nil {
		return nil, err
	}
	return previous, nil
}

func applyLockedPointerChanges(db *database.PebbleDB, bucket string, changes []pointerChange, ops []database.BatchOp) error {
	if !usageTracked(bucket) {
		return db.ApplyBatch(append(ops, pointerOps(bucket, changes)...))
	}

	deltas := map[int]BucketUsage{}
	for _, c := range changes {
		previous, err := readPointer(db, bucket, c.key)
		if err != nil {
			return err
		}

		shard := usageShard(bucket, c.key)
		deltas[shard] = deltas[shard].add(c.usage()).sub(PointerUsage(previous))
	}

	counterOps, err := usageCounterOps(db, bucket, deltas)
	if err != nil {
		return err
	}

	ops = append(ops, pointerOps(bucket, changes)...)
	return db.ApplyBatch(append(ops, counterOps...))
}

func pointerOps(bucket string, changes []pointerChange) []database.BatchOp {
	ops := make([]database.BatchOp, 0, len(changes))
	for _, c := range changes {
		ops = append(ops, database.BatchOp{Key: LocalMetadataStore{}.key(bucket, c.key), Value: c.value, Delete: c.remove})
	}
	return ops
}

func readPointer(db *database.PebbleDB, bucket, key string) ([]byte, error) {
	raw, err := db.Get(LocalMetadataStore{}.key(bucket, key))
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read current pointer %s/%s: %w", bucket, key, err)
	}
	return raw, nil
}

func usageCounterOps(db *database.PebbleDB, bucket string, deltas map[int]BucketUsage) ([]database.BatchOp, error) {
	var ops []database.BatchOp
	for shard, delta := range deltas {
		if delta.isZero() {
			continue
		}

		key := usageShardKey(bucket, shard)
		current, err := readUsageShard(db, key)
		if err != nil {
			return nil, err
		}

		next := current.add(delta)
		if next.isZero() {
			ops = append(ops, database.BatchOp{Key: key, Delete: true})
			continue
		}
		ops = append(ops, database.BatchOp{Key: key, Value: encodeUsage(next)})
	}
	return ops, nil
}

func readUsageShard(db *database.PebbleDB, key []byte) (BucketUsage, error) {
	raw, err := db.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return BucketUsage{}, nil
	}
	if err != nil {
		return BucketUsage{}, fmt.Errorf("read usage counter %s: %w", key, err)
	}

	u, err := decodeUsage(raw)
	if err != nil {
		return BucketUsage{}, fmt.Errorf("decode usage counter %s: %w", key, err)
	}
	return u, nil
}

// UsageCounter is a metadata store that counts a bucket's usage itself, such as a cluster where
// each object is held by several nodes.
type UsageCounter interface {
	BucketUsage(bucket string) (BucketUsage, error)
	UsageResetOps(bucket string, created bool) ([]database.BatchOp, error)
}

// UsageResetOps returns the writes that clear the usage the store keeps for bucket, to commit
// with the creation or the deletion of the bucket.
func UsageResetOps(bucket string, created bool) ([]database.BatchOp, error) {
	if counter, ok := ActiveMetadataStore().(UsageCounter); ok {
		return counter.UsageResetOps(bucket, created)
	}
	return nil, nil
}

// BucketUsageOf returns the usage of bucket across the store in use.
func BucketUsageOf(bucket string) (BucketUsage, error) {
	if counter, ok := ActiveMetadataStore().(UsageCounter); ok {
		return counter.BucketUsage(bucket)
	}
	return ReadBucketUsage(bucket)
}

// ReadBucketUsage returns the usage of the copies this node holds.
func ReadBucketUsage(bucket string) (BucketUsage, error) {
	db := database.LocalStore()
	if db == nil {
		return BucketUsage{}, ErrDatabaseClosed
	}

	complete, err := db.Exist([]byte(usageCompleteKey))
	if err != nil {
		return BucketUsage{}, fmt.Errorf("read usage backfill marker: %w", err)
	}
	if !complete {
		return scanBucketUsage(db, bucket)
	}
	return readUsageCounters(db, bucket)
}

func readUsageCounters(db *database.PebbleDB, bucket string) (BucketUsage, error) {
	it, err := db.NewIteratorWithPrefix(usageBucketPrefix(bucket))
	if err != nil {
		return BucketUsage{}, fmt.Errorf("iterate usage counters of %s: %w", bucket, err)
	}
	defer it.Close()

	var total BucketUsage
	for it.First(); it.Valid(); it.Next() {
		u, err := decodeUsage(it.Value())
		if err != nil {
			return BucketUsage{}, fmt.Errorf("decode usage counter %s: %w", it.Key(), err)
		}
		total = total.add(u)
	}

	if err := it.Error(); err != nil {
		return BucketUsage{}, fmt.Errorf("iterate usage counters of %s: %w", bucket, err)
	}
	return total, nil
}

func scanBucketUsage(db *database.PebbleDB, bucket string) (BucketUsage, error) {
	it, err := db.NewIteratorWithPrefix([]byte(metadataPrefix + bucket + "/"))
	if err != nil {
		return BucketUsage{}, fmt.Errorf("scan usage of %s: %w", bucket, err)
	}
	defer it.Close()

	var total BucketUsage
	for it.First(); it.Valid(); it.Next() {
		total = total.add(PointerUsage(it.Value()))
	}

	if err := it.Error(); err != nil {
		return BucketUsage{}, fmt.Errorf("scan usage of %s: %w", bucket, err)
	}
	return total, nil
}

const usageDeleteBatchSize = 512

func DeleteBucketPointers(bucket string, keys []string) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	if !usageTracked(bucket) {
		return db.DeleteBatch(pointerKeys(bucket, keys))
	}

	byShard := map[int][]pointerChange{}
	for _, k := range keys {
		shard := usageShard(bucket, k)
		byShard[shard] = append(byShard[shard], pointerChange{key: k, remove: true})
	}

	for shard, changes := range byShard {
		for batch := range slices.Chunk(changes, usageDeleteBatchSize) {
			if err := applyPointerChanges(db, bucket, batch, nil); err != nil {
				return fmt.Errorf("delete %d pointers of %s in usage shard %d: %w", len(batch), bucket, shard, err)
			}
		}
	}
	return nil
}

func pointerKeys(bucket string, keys []string) [][]byte {
	out := make([][]byte, 0, len(keys))
	for _, k := range keys {
		out = append(out, LocalMetadataStore{}.key(bucket, k))
	}
	return out
}
