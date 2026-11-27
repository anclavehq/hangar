package storage

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/sowahq/hangar/internal/database"
)

const (
	keyDecodeCompleteKey  = "migration:object-key-decode:complete"
	keyDecodeTargetPrefix = "migration:object-key-decode:target:"
	keyDecodeBatchSize    = 256
)

type keyFamily struct {
	prefix    string
	hasSuffix bool
	rewrite   func(raw []byte, key string) ([]byte, int64, error)
}

var objectKeyFamilies = []keyFamily{
	{prefix: metadataPrefix, rewrite: rewriteMetadataKey},
	{prefix: versionPrefix, hasSuffix: true, rewrite: rewriteMetadataKey},
	{prefix: mpuPrefix, hasSuffix: true, rewrite: rewriteMultipartHeaderKey},
	{prefix: mpuPartPrefix, hasSuffix: true, rewrite: reencodeMultipartPart},
}

type KeyDecodeStats struct {
	Migrated   int
	Collisions int
}

type escapedRecord struct {
	family    keyFamily
	sourceKey []byte
	targetKey []byte
	bucket    string
	key       string
	value     []byte
}

type keyDecodeBatch struct {
	db      *database.PebbleDB
	ops     []database.BatchOp
	pending map[string][]byte
	stats   *KeyDecodeStats
}

func MigrateEscapedObjectKeys() (KeyDecodeStats, error) {
	var stats KeyDecodeStats

	db := database.LocalStore()
	if db == nil {
		return stats, ErrDatabaseClosed
	}

	complete, err := db.Exist([]byte(keyDecodeCompleteKey))
	if err != nil {
		return stats, fmt.Errorf("read key decode marker: %w", err)
	}

	if !complete {
		for _, family := range objectKeyFamilies {
			if err := migrateKeyFamily(db, family, &stats); err != nil {
				return stats, fmt.Errorf("decode %s keys: %w", family.prefix, err)
			}
		}

		if err := db.Put([]byte(keyDecodeCompleteKey), []byte{1}); err != nil {
			return stats, fmt.Errorf("write key decode marker: %w", err)
		}
	}

	if err := clearKeyDecodeTargets(db); err != nil {
		return stats, fmt.Errorf("clear key decode progress: %w", err)
	}

	return stats, nil
}

func migrateKeyFamily(db *database.PebbleDB, family keyFamily, stats *KeyDecodeStats) error {
	it, err := db.NewIteratorWithPrefix([]byte(family.prefix))
	if err != nil {
		return fmt.Errorf("open iterator: %w", err)
	}
	defer it.Close()

	batch := &keyDecodeBatch{db: db, pending: map[string][]byte{}, stats: stats}
	currentBucket := ""

	for it.First(); it.Valid(); it.Next() {
		rec, ok := parseEscapedRecord(family, it.Key())
		if !ok {
			continue
		}

		if rec.bucket != currentBucket || len(batch.ops) >= keyDecodeBatchSize {
			if err := batch.commit(); err != nil {
				return err
			}
			currentBucket = rec.bucket
		}

		alreadyMigrated, err := db.Exist(keyDecodeTargetMarker(rec.sourceKey))
		if err != nil {
			return fmt.Errorf("read progress for %q: %w", rec.sourceKey, err)
		}
		if alreadyMigrated {
			continue
		}

		rec.value = append([]byte(nil), it.Value()...)
		if err := batch.add(rec); err != nil {
			return err
		}
	}

	if err := it.Error(); err != nil {
		return fmt.Errorf("iterate: %w", err)
	}

	return batch.commit()
}

func parseEscapedRecord(family keyFamily, pebbleKey []byte) (escapedRecord, bool) {
	rest := strings.TrimPrefix(string(pebbleKey), family.prefix)

	bucket, afterBucket, found := strings.Cut(rest, "/")
	if !found {
		return escapedRecord{}, false
	}

	rawKey, suffix := afterBucket, ""
	if family.hasSuffix {
		sep := strings.IndexByte(afterBucket, 0)
		if sep < 0 {
			return escapedRecord{}, false
		}
		rawKey, suffix = afterBucket[:sep], afterBucket[sep:]
	}

	if !strings.Contains(rawKey, "%") {
		return escapedRecord{}, false
	}

	decoded, err := url.PathUnescape(rawKey)
	if err != nil || decoded == rawKey {
		return escapedRecord{}, false
	}

	return escapedRecord{
		family:    family,
		sourceKey: append([]byte(nil), pebbleKey...),
		targetKey: []byte(family.prefix + bucket + "/" + decoded + suffix),
		bucket:    bucket,
		key:       decoded,
	}, true
}

func (b *keyDecodeBatch) add(rec escapedRecord) error {
	value, sourceTime, err := rec.family.rewrite(rec.value, rec.key)
	if err != nil {
		return fmt.Errorf("rewrite %q: %w", rec.sourceKey, err)
	}

	existing, found, err := b.lookupTarget(rec.targetKey)
	if err != nil {
		return err
	}

	if found {
		b.stats.Collisions++
		keepSource := sourceTime > recordTimestamp(rec.family, existing)
		log.Warn().
			Str("source", string(rec.sourceKey)).
			Str("target", string(rec.targetKey)).
			Bool("kept_source", keepSource).
			Msg("escaped and decoded object keys collide; keeping the newest record")

		if !keepSource {
			value = nil
		}
	}

	if value != nil {
		b.ops = append(b.ops, database.BatchOp{Key: rec.targetKey, Value: value})
		b.pending[string(rec.targetKey)] = value
	}

	b.ops = append(b.ops,
		database.BatchOp{Key: rec.sourceKey, Delete: true},
		database.BatchOp{Key: keyDecodeTargetMarker(rec.targetKey), Value: []byte{1}},
	)
	b.stats.Migrated++
	return nil
}

func (b *keyDecodeBatch) lookupTarget(target []byte) ([]byte, bool, error) {
	if v, ok := b.pending[string(target)]; ok {
		return v, true, nil
	}

	v, err := b.db.Get(target)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %q: %w", target, err)
	}

	return v, true, nil
}

func (b *keyDecodeBatch) commit() error {
	if len(b.ops) == 0 {
		return nil
	}

	if err := b.db.ApplyBatch(b.ops); err != nil {
		return fmt.Errorf("commit batch of %d ops: %w", len(b.ops), err)
	}

	b.ops = b.ops[:0]
	clear(b.pending)
	return nil
}

func rewriteMetadataKey(raw []byte, key string) ([]byte, int64, error) {
	m, err := DecodeMetadata(raw)
	if err != nil {
		return nil, 0, fmt.Errorf("decode record: %w", err)
	}

	m.Key = key
	return encodeMetadata(m), m.CreatedAt, nil
}

func rewriteMultipartHeaderKey(raw []byte, key string) ([]byte, int64, error) {
	h, err := decodeMultipartHeader(raw)
	if err != nil {
		return nil, 0, fmt.Errorf("decode record: %w", err)
	}

	h.Key = key
	return encodeMultipartHeader(h), h.CreatedAt, nil
}

func reencodeMultipartPart(raw []byte, _ string) ([]byte, int64, error) {
	p, err := decodeMultipartPart(raw)
	if err != nil {
		return nil, 0, fmt.Errorf("decode record: %w", err)
	}

	return encodeMultipartPart(p), p.UploadedAt, nil
}

func recordTimestamp(family keyFamily, raw []byte) int64 {
	_, t, err := family.rewrite(raw, "")
	if err != nil {
		return 0
	}
	return t
}

func keyDecodeTargetMarker(target []byte) []byte {
	return append([]byte(keyDecodeTargetPrefix), target...)
}

func clearKeyDecodeTargets(db *database.PebbleDB) error {
	it, err := db.NewIteratorWithPrefix([]byte(keyDecodeTargetPrefix))
	if err != nil {
		return fmt.Errorf("open iterator: %w", err)
	}
	defer it.Close()

	keys := make([][]byte, 0, keyDecodeBatchSize)
	for it.First(); it.Valid(); it.Next() {
		keys = append(keys, append([]byte(nil), it.Key()...))
		if len(keys) < keyDecodeBatchSize {
			continue
		}

		if err := db.DeleteBatch(keys); err != nil {
			return fmt.Errorf("delete %d markers: %w", len(keys), err)
		}
		keys = keys[:0]
	}

	if err := it.Error(); err != nil {
		return fmt.Errorf("iterate: %w", err)
	}

	if err := db.DeleteBatch(keys); err != nil {
		return fmt.Errorf("delete %d markers: %w", len(keys), err)
	}

	return nil
}
