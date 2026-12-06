package cluster

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble"
	"google.golang.org/protobuf/proto"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	metadataRecordPrefix    = "metadata:"
	metadataVersionPrefix   = "mver:"
	metadataTombstonePrefix = "mtomb:"
	metadataVersionHeader   = 9
	metadataTombstoneFlag   = 1

	walRecordOp = "rec"
)

// metadataReplica holds this node's copies of object metadata. Each copy carries the ballot of
// the write that produced it, and a write is applied only when its ballot is newer, so copies
// written in any order by any coordinator converge on the same record.
type metadataReplica struct {
	clock   *hybridClock
	stripes keyStripes
	local   storage.LocalMetadataStore

	restoring atomic.Bool
	leases    *keyLeases
}

var errMetadataRestoring = errors.New("object metadata restored from a backup is not checked against the other owners yet")

// serving refuses to hand out copies restored from a backup: they may hold records deleted since,
// whose tombstones are gone, and a read would bring them back.
func (m *metadataReplica) serving() error {
	if m.restoring.Load() {
		return errMetadataRestoring
	}
	return nil
}

func newMetadataReplica(now func() time.Time) *metadataReplica {
	return &metadataReplica{clock: newHybridClock(now), leases: newKeyLeases(now)}
}

func metadataVersionKey(bucket, key string) []byte {
	if bucket == "" {
		return []byte(metadataVersionPrefix + key)
	}
	return []byte(metadataVersionPrefix + bucket + "/" + key)
}

// metadataTombstoneKey indexes a tombstone so the purge scans tombstones only. Its value is the
// bucket, which the key alone cannot give back when the object key holds a slash.
func metadataTombstoneKey(bucket, key string) []byte {
	return append([]byte(metadataTombstonePrefix), metadataVersionKey(bucket, key)[len(metadataVersionPrefix):]...)
}

func encodeMetadataVersion(b ballot, tombstone bool) []byte {
	out := make([]byte, metadataVersionHeader, metadataVersionHeader+len(b.origin))
	binary.BigEndian.PutUint64(out, b.clock)
	if tombstone {
		out[8] = metadataTombstoneFlag
	}
	return append(out, b.origin...)
}

func decodeMetadataVersion(raw []byte) (ballot, bool, error) {
	if len(raw) < metadataVersionHeader {
		return ballot{}, false, fmt.Errorf("metadata version of %d bytes is truncated", len(raw))
	}
	b := ballot{clock: binary.BigEndian.Uint64(raw), origin: string(raw[metadataVersionHeader:])}
	return b, raw[8] == metadataTombstoneFlag, nil
}

func recordBallot(record *rpc.MetadataRecord) ballot {
	return ballot{clock: record.GetClock(), origin: record.GetOrigin()}
}

// read returns the local copy of bucket/key. A copy written before versions existed has a zero
// ballot, so any versioned write outranks it.
func (m *metadataReplica) read(bucket, key string) (*rpc.MetadataRecord, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, storage.ErrDatabaseClosed
	}

	record := &rpc.MetadataRecord{Bucket: bucket, Key: key}

	raw, err := m.local.GetRaw(bucket, key)
	switch {
	case err == nil:
		record.Metadata, record.Found = raw, true
	case !errors.Is(err, pebble.ErrNotFound):
		return nil, fmt.Errorf("read metadata %s/%s: %w", bucket, key, err)
	}

	version, err := db.Get(metadataVersionKey(bucket, key))
	if errors.Is(err, pebble.ErrNotFound) {
		return record, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read metadata version %s/%s: %w", bucket, key, err)
	}

	b, tombstone, err := decodeMetadataVersion(version)
	if err != nil {
		return nil, fmt.Errorf("metadata %s/%s: %w", bucket, key, err)
	}
	record.Clock, record.Origin, record.Tombstone, record.Found = b.clock, b.origin, tombstone, true
	if tombstone {
		record.Metadata = nil
	}
	return record, nil
}

// apply stores record when its ballot is newer than the local copy's, and logs it for peers that
// catch up. It reports whether the record was applied, and the clock of the local copy when that
// copy outranks the record: a writer whose clock lags learns it and writes again above it.
func (m *metadataReplica) apply(record *rpc.MetadataRecord) (bool, uint64, error) {
	incoming := recordBallot(record)
	if incoming.clock == 0 || incoming.origin == "" {
		return false, 0, fmt.Errorf("metadata record %s/%s has no ballot", record.GetBucket(), record.GetKey())
	}
	m.clock.observe(incoming.clock)

	versionKey := metadataVersionKey(record.Bucket, record.Key)
	unlock := m.stripes.lock([][]byte{versionKey})
	defer unlock()

	if record.Lease != "" && !m.leases.live(record.Bucket, record.Key, record.Lease) {
		return false, 0, fmt.Errorf("metadata %s/%s: %w", record.Bucket, record.Key, errKeyLeaseLost)
	}

	current, err := m.read(record.Bucket, record.Key)
	if err != nil {
		return false, 0, err
	}
	if stored := recordBallot(current); !incoming.newerThan(stored) {
		if stored == incoming {
			return false, 0, nil
		}
		return false, stored.clock, nil
	}

	logged, err := proto.Marshal(&rpc.MetadataRecord{
		Bucket: record.Bucket, Key: record.Key, Metadata: record.Metadata,
		Clock: record.Clock, Origin: record.Origin, Tombstone: record.Tombstone,
	})
	if err != nil {
		return false, 0, fmt.Errorf("encode metadata record %s/%s: %w", record.Bucket, record.Key, err)
	}

	db := database.LocalStore()
	if db == nil {
		return false, 0, storage.ErrDatabaseClosed
	}
	err = appendWALWith(db, walRecordOp, record.Bucket, record.Key, logged, func(walOps []database.BatchOp) error {
		ops := append([]database.BatchOp{
			{Key: versionKey, Value: encodeMetadataVersion(incoming, record.Tombstone)},
			{Key: metadataTombstoneKey(record.Bucket, record.Key), Value: []byte(record.Bucket), Delete: !record.Tombstone},
		}, walOps...)
		return m.local.ApplyRaw(record.Bucket, record.Key, record.Metadata, record.Tombstone, ops)
	})
	if err != nil {
		return false, 0, fmt.Errorf("store metadata %s/%s: %w", record.Bucket, record.Key, err)
	}
	return true, 0, nil
}

// dropCopy removes the local copy of bucket/key, record or tombstone, if it still holds ballot b.
func (m *metadataReplica) dropCopy(bucket, key string, b ballot) error {
	versionKey := metadataVersionKey(bucket, key)
	unlock := m.stripes.lock([][]byte{versionKey})
	defer unlock()

	current, err := m.read(bucket, key)
	if err != nil {
		return err
	}
	if !current.Found || recordBallot(current) != b {
		return nil
	}

	ops := []database.BatchOp{
		{Key: versionKey, Delete: true},
		{Key: metadataTombstoneKey(bucket, key), Delete: true},
	}
	if err := m.local.ApplyRaw(bucket, key, nil, true, ops); err != nil {
		return fmt.Errorf("drop metadata copy %s/%s: %w", bucket, key, err)
	}
	return nil
}

// scan walks the copies whose bucket/key starts with prefix, from start on, in key order: records
// and tombstones, each with its ballot.
func (m *metadataReplica) scan(prefix, start string, fn func(*rpc.MetadataEntry) bool) error {
	db := database.LocalStore()
	if db == nil {
		return storage.ErrDatabaseClosed
	}

	records, err := openSuffixIterator(db, metadataRecordPrefix, prefix, start)
	if err != nil {
		return err
	}
	defer records.close()

	tombstones, err := openSuffixIterator(db, metadataTombstonePrefix, prefix, start)
	if err != nil {
		return err
	}
	defer tombstones.close()

	for records.valid() || tombstones.valid() {
		suffix := tombstones.suffix()
		var value []byte
		if !tombstones.valid() || (records.valid() && records.suffix() <= suffix) {
			suffix, value = records.suffix(), records.it.Value()
		}

		entry, err := scannedEntry(db, suffix, value)
		if err != nil {
			return err
		}
		records.skip(suffix)
		tombstones.skip(suffix)

		if entry != nil && !fn(entry) {
			return nil
		}
	}
	return errors.Join(records.it.Error(), tombstones.it.Error())
}

func scannedEntry(db *database.PebbleDB, suffix string, value []byte) (*rpc.MetadataEntry, error) {
	entry := &rpc.MetadataEntry{Key: suffix}

	version, err := db.Get([]byte(metadataVersionPrefix + suffix))
	switch {
	case errors.Is(err, pebble.ErrNotFound):
		if value == nil {
			return nil, nil
		}
	case err != nil:
		return nil, fmt.Errorf("read metadata version %s: %w", suffix, err)
	default:
		b, tombstone, err := decodeMetadataVersion(version)
		if err != nil {
			return nil, fmt.Errorf("metadata %s: %w", suffix, err)
		}
		entry.Clock, entry.Origin, entry.Tombstone = b.clock, b.origin, tombstone
	}

	if !entry.Tombstone {
		if value == nil {
			return nil, nil
		}
		entry.Metadata = bytes.Clone(value)
	}
	return entry, nil
}

type suffixIterator struct {
	it     *database.Iterator
	prefix int
}

func openSuffixIterator(db *database.PebbleDB, keyPrefix, prefix, start string) (*suffixIterator, error) {
	it, err := db.NewIteratorWithPrefix([]byte(keyPrefix + prefix))
	if err != nil {
		return nil, fmt.Errorf("scan %s%s: %w", keyPrefix, prefix, err)
	}
	it.SeekGE([]byte(keyPrefix + max(prefix, start)))
	return &suffixIterator{it: it, prefix: len(keyPrefix)}, nil
}

func (s *suffixIterator) valid() bool {
	return s.it.Valid()
}

func (s *suffixIterator) suffix() string {
	if !s.it.Valid() {
		return ""
	}
	return string(s.it.Key()[s.prefix:])
}

func (s *suffixIterator) skip(suffix string) {
	if s.it.Valid() && s.suffix() == suffix {
		s.it.Next()
	}
}

func (s *suffixIterator) close() {
	_ = s.it.Close()
}

// applyWALEntry applies a record a peer logged, when this node owns it. A copy kept outside the
// owners would outlive the record's tombstone and could bring the record back.
func (m *metadataReplica) applyWALEntry(e *WALEntry, owns func(bucket, key string) bool) error {
	if e.Op != walRecordOp {
		return nil
	}

	record := &rpc.MetadataRecord{}
	if err := proto.Unmarshal(e.Value, record); err != nil {
		return fmt.Errorf("decode metadata record of WAL entry %d: %w", e.Seq, err)
	}
	if !owns(record.Bucket, record.Key) {
		return nil
	}
	_, _, err := m.apply(record)
	return err
}

type metadataService struct {
	replica        *metadataReplica
	sameRestoreCut func(cut string) bool
}

func (s metadataService) PutMetadata(record *rpc.MetadataRecord) (uint64, error) {
	_, newer, err := s.replica.apply(record)
	return newer, err
}

func (s metadataService) LockKey(request *rpc.KeyLease) (*rpc.KeyLeaseGrant, error) {
	return s.replica.leases.grant(request)
}

func (s metadataService) UnlockKey(request *rpc.KeyLease) {
	s.replica.leases.release(request)
}

func (s metadataService) GetMetadata(bucket, key string) (*rpc.MetadataRecord, error) {
	if err := s.replica.serving(); err != nil {
		return nil, err
	}
	return s.replica.read(bucket, key)
}

// MetadataVersion answers a peer restored from the same cluster backup even while this node's
// copies wait for the check against the other owners: both hold the same copies.
func (s metadataService) MetadataVersion(bucket, key, restoreCut string) (*rpc.MetadataRecord, error) {
	if !s.sameRestoreCut(restoreCut) {
		if err := s.replica.serving(); err != nil {
			return nil, err
		}
	}
	return s.replica.read(bucket, key)
}

func (s metadataService) ScanMetadata(prefix, start string, fn func(*rpc.MetadataEntry) bool) error {
	if err := s.replica.serving(); err != nil {
		return err
	}
	return s.replica.scan(prefix, start, fn)
}
