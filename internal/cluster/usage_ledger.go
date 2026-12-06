package cluster

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	usageLedgerPrefix  = "usagecontrib:"
	usageReconcileName = "reconcile"
	usageNodePrefix    = "node/"
	usageValueLen      = 16

	usageReconcileEvery = time.Hour
	usageSeedEvery      = time.Minute

	// usageFlushEvery groups the usage changes of a second into one replicated write, instead of
	// a synced write per object.
	usageFlushEvery    = time.Second
	bucketRecordPrefix = "bucket:"
)

// usageLedger keeps the usage of each bucket as a sum of contributions, one per node and one for
// the reconciliation. A node adds to its own contribution the exact change of each write it makes
// under the key's lease, which knows the record before and after. Contributions are cluster-wide
// settings, so every node reads the usage locally, even with members down. Changes wait in memory
// until the next flush; a crash loses at most that second, which the next reconciliation counts.
type usageLedger struct {
	db *database.PebbleDB

	// stored serialises the flushes with the reads of the stored contributions, so a read never
	// counts a change both as pending and as stored.
	stored sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]storage.BucketUsage
}

func usageLedgerBucketPrefix(bucket string) []byte {
	return []byte(usageLedgerPrefix + bucket + "/")
}

func usageLedgerKey(bucket, contributor string) []byte {
	return []byte(usageLedgerPrefix + bucket + "/" + contributor)
}

func encodeLedgerUsage(u storage.BucketUsage) []byte {
	buf := make([]byte, usageValueLen)
	binary.BigEndian.PutUint64(buf[:8], uint64(u.Bytes))
	binary.BigEndian.PutUint64(buf[8:], uint64(u.Objects))
	return buf
}

func decodeLedgerUsage(raw []byte) (storage.BucketUsage, error) {
	if len(raw) != usageValueLen {
		return storage.BucketUsage{}, fmt.Errorf("usage contribution has %d bytes, want %d", len(raw), usageValueLen)
	}
	return storage.BucketUsage{Bytes: int64(binary.BigEndian.Uint64(raw[:8])), Objects: int64(binary.BigEndian.Uint64(raw[8:]))}, nil
}

func (l *usageLedger) contribution(key []byte) (storage.BucketUsage, bool, error) {
	raw, err := l.db.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return storage.BucketUsage{}, false, nil
	}
	if err != nil {
		return storage.BucketUsage{}, false, fmt.Errorf("read %s: %w", key, err)
	}
	usage, err := decodeLedgerUsage(raw)
	return usage, true, err
}

func (l *usageLedger) add(key []byte, delta storage.BucketUsage) {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	if l.pending == nil {
		l.pending = map[string]storage.BucketUsage{}
	}
	current := l.pending[string(key)]
	l.pending[string(key)] = storage.BucketUsage{Bytes: current.Bytes + delta.Bytes, Objects: current.Objects + delta.Objects}
}

func (l *usageLedger) pendingUnder(prefix []byte) storage.BucketUsage {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	var sum storage.BucketUsage
	for key, delta := range l.pending {
		if strings.HasPrefix(key, string(prefix)) {
			sum.Bytes += delta.Bytes
			sum.Objects += delta.Objects
		}
	}
	return sum
}

// flush stores the pending changes in one replicated batch. On failure they go back to pending.
func (l *usageLedger) flush() error {
	l.stored.Lock()
	defer l.stored.Unlock()

	l.pendingMu.Lock()
	changes := l.pending
	l.pending = nil
	l.pendingMu.Unlock()
	if len(changes) == 0 {
		return nil
	}

	ops := make([]database.BatchOp, 0, len(changes))
	for key, delta := range changes {
		current, _, err := l.contribution([]byte(key))
		if err != nil {
			l.restore(changes)
			return err
		}
		next := storage.BucketUsage{Bytes: current.Bytes + delta.Bytes, Objects: current.Objects + delta.Objects}
		ops = append(ops, database.BatchOp{Key: []byte(key), Value: encodeLedgerUsage(next)})
	}
	if err := l.db.ApplyBatch(ops); err != nil {
		l.restore(changes)
		return fmt.Errorf("record %d usage contributions: %w", len(ops), err)
	}
	return nil
}

func (l *usageLedger) restore(changes map[string]storage.BucketUsage) {
	for key, delta := range changes {
		l.add([]byte(key), delta)
	}
}

func (l *usageLedger) dropPending(bucket string) {
	prefix := string(usageLedgerBucketPrefix(bucket))
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	for key := range l.pending {
		if strings.HasPrefix(key, prefix) {
			delete(l.pending, key)
		}
	}
}

// total sums the contributions of bucket. A bucket created before the ledger has no
// reconciliation yet: its total is unknown until the first reconciliation counts it.
func (l *usageLedger) total(bucket string) (storage.BucketUsage, bool, error) {
	l.stored.Lock()
	defer l.stored.Unlock()

	it, err := l.db.NewIteratorWithPrefix(usageLedgerBucketPrefix(bucket))
	if err != nil {
		return storage.BucketUsage{}, false, fmt.Errorf("read usage contributions of %s: %w", bucket, err)
	}
	defer it.Close()

	reconcileKey := usageLedgerKey(bucket, usageReconcileName)
	var total storage.BucketUsage
	seeded := false
	for it.First(); it.Valid(); it.Next() {
		usage, err := decodeLedgerUsage(it.Value())
		if err != nil {
			return storage.BucketUsage{}, false, fmt.Errorf("decode %s: %w", it.Key(), err)
		}
		total.Bytes += usage.Bytes
		total.Objects += usage.Objects
		seeded = seeded || bytes.Equal(it.Key(), reconcileKey)
	}
	pending := l.pendingUnder(usageLedgerBucketPrefix(bucket))
	total.Bytes += pending.Bytes
	total.Objects += pending.Objects
	return total, seeded, it.Error()
}

// resetOps clears every contribution of bucket. A new bucket also gets a zero reconciliation:
// its ledger is complete from its first object on.
func (l *usageLedger) resetOps(bucket string, created bool) ([]database.BatchOp, error) {
	l.dropPending(bucket)

	it, err := l.db.NewIteratorWithPrefix(usageLedgerBucketPrefix(bucket))
	if err != nil {
		return nil, fmt.Errorf("read usage contributions of %s: %w", bucket, err)
	}
	defer it.Close()

	var ops []database.BatchOp
	for it.First(); it.Valid(); it.Next() {
		ops = append(ops, database.BatchOp{Key: bytes.Clone(it.Key()), Delete: true})
	}
	if err := it.Error(); err != nil {
		return nil, fmt.Errorf("read usage contributions of %s: %w", bucket, err)
	}
	if created {
		ops = append(ops, database.BatchOp{Key: usageLedgerKey(bucket, usageReconcileName), Value: encodeLedgerUsage(storage.BucketUsage{})})
	}
	return ops, nil
}

func (s *ClusteredMetadataStore) ledger() *usageLedger {
	if s.rt == nil {
		return nil
	}
	return s.rt.usage
}

// BucketUsage returns the usage of bucket from its ledger, or, for a bucket the ledger has not
// counted yet, an estimate from the copies every member holds.
func (s *ClusteredMetadataStore) BucketUsage(bucket string) (storage.BucketUsage, error) {
	if ledger := s.ledger(); ledger != nil {
		total, seeded, err := ledger.total(bucket)
		if err != nil {
			return storage.BucketUsage{}, err
		}
		if seeded {
			return total, nil
		}
	}
	return s.estimatedUsage(bucket)
}

func (s *ClusteredMetadataStore) UsageResetOps(bucket string, created bool) ([]database.BatchOp, error) {
	ledger := s.ledger()
	if ledger == nil {
		return nil, nil
	}
	return ledger.resetOps(bucket, created)
}

func (s *ClusteredMetadataStore) recordUsageChange(bucket string, previous, next []byte) {
	ledger := s.ledger()
	if ledger == nil {
		return
	}
	before, after := storage.PointerUsage(previous), storage.PointerUsage(next)
	delta := storage.BucketUsage{Bytes: after.Bytes - before.Bytes, Objects: after.Objects - before.Objects}
	if delta == (storage.BucketUsage{}) {
		return
	}
	ledger.add(usageLedgerKey(bucket, usageNodePrefix+string(s.cl.Self())), delta)
}

// RunUsageFlush stores the pending usage changes every second, and once more on shutdown.
func (r *Runtime) RunUsageFlush(ctx context.Context) {
	if r.usage == nil {
		return
	}
	ticker := time.NewTicker(usageFlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := r.usage.flush(); err != nil {
				log.Warn().Err(err).Msg("Failed to store the last usage changes; the next reconciliation counts them.")
			}
			return
		case <-ticker.C:
		}
		if err := r.usage.flush(); err != nil {
			log.Warn().Err(err).Msg("Failed to store usage changes; retrying on the next flush.")
		}
	}
}

// RunUsageReconcile recounts on the leader the usage of each bucket from a cluster-wide listing,
// and stores the difference with the ledger as the reconciliation: every hour, and every minute
// for a bucket the ledger has not counted yet. It counts the buckets written before the ledger
// existed, and corrects the changes a crash or a failed write left out. A bucket whose ledger
// moved during the listing is left to the next pass.
func (r *Runtime) RunUsageReconcile(ctx context.Context) {
	if r.usage == nil {
		return
	}
	ticker := time.NewTicker(usageSeedEvery)
	defer ticker.Stop()
	reconciled := map[string]time.Time{}
	for {
		if r.Cluster.IsGCLeader() {
			r.reconcileUsage(ctx, reconciled)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runtime) reconcileUsage(ctx context.Context, reconciled map[string]time.Time) {
	buckets, err := r.usage.buckets()
	if err != nil {
		log.Warn().Err(err).Msg("Usage reconciliation could not list the buckets.")
		return
	}
	store := NewClusteredMetadataStore(r)
	for _, bucket := range buckets {
		if ctx.Err() != nil {
			return
		}
		_, seeded, err := r.usage.total(bucket)
		if err != nil {
			log.Warn().Err(err).Str("bucket", bucket).Msg("Usage reconciliation could not read the ledger.")
			continue
		}
		if seeded && time.Since(reconciled[bucket]) < usageReconcileEvery {
			continue
		}
		err = store.reconcileBucketUsage(bucket)
		switch {
		case err == nil:
			reconciled[bucket] = time.Now()
		case errors.Is(err, errUsageMoved):
			log.Debug().Str("bucket", bucket).Msg("Usage reconciliation skipped a bucket written during its count.")
		default:
			log.Warn().Err(err).Str("bucket", bucket).Msg("Usage reconciliation failed.")
		}
	}
}

var errUsageMoved = errors.New("the usage ledger moved during the count")

func (s *ClusteredMetadataStore) reconcileBucketUsage(bucket string) error {
	ledger := s.ledger()
	before, _, err := ledger.total(bucket)
	if err != nil {
		return err
	}

	var counted storage.BucketUsage
	err = s.ListRaw(storage.BucketMetadataPrefix(bucket), "", func(_, value []byte) bool {
		usage := storage.PointerUsage(value)
		counted.Bytes += usage.Bytes
		counted.Objects += usage.Objects
		return true
	})
	if err != nil {
		return fmt.Errorf("count usage of %s: %w", bucket, err)
	}

	after, _, err := ledger.total(bucket)
	if err != nil {
		return err
	}
	if after != before {
		return errUsageMoved
	}

	correction := storage.BucketUsage{Bytes: counted.Bytes - after.Bytes, Objects: counted.Objects - after.Objects}
	key := usageLedgerKey(bucket, usageReconcileName)
	if _, seeded, err := ledger.contribution(key); err != nil || (seeded && correction == (storage.BucketUsage{})) {
		return err
	}
	if correction != (storage.BucketUsage{}) {
		log.Info().Str("bucket", bucket).Int64("bytes", correction.Bytes).Int64("objects", correction.Objects).Msg("Usage reconciliation corrected the bucket usage.")
	}
	ledger.add(key, correction)
	return ledger.flush()
}

func (l *usageLedger) buckets() ([]string, error) {
	it, err := l.db.NewIteratorWithPrefix([]byte(bucketRecordPrefix))
	if err != nil {
		return nil, fmt.Errorf("list buckets: %w", err)
	}
	defer it.Close()

	var out []string
	for it.First(); it.Valid(); it.Next() {
		name := strings.TrimPrefix(string(it.Key()), bucketRecordPrefix)
		if name != "" && !strings.Contains(name, "/") {
			out = append(out, name)
		}
	}
	return out, it.Error()
}
