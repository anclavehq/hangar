package storage

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	keyDecodeCompleteKey  = "migration:object-key-decode:complete"
	keyDecodeTargetPrefix = "migration:object-key-decode:target:"
	keyDecodeBatchSize    = 256
)

type keyFamily struct {
	prefix    string
	hasSuffix bool
	rewrite   func(raw []byte, key string) ([]byte, error)
}

var multipartHeaderFamily = keyFamily{prefix: mpuPrefix, hasSuffix: true, rewrite: rewriteMultipartHeaderKey}

var objectKeyFamilies = []keyFamily{
	{prefix: metadataPrefix, rewrite: rewriteMetadataKey},
	{prefix: versionPrefix, hasSuffix: true, rewrite: rewriteMetadataKey},
	multipartHeaderFamily,
	{prefix: mpuPartPrefix, hasSuffix: true, rewrite: reencodeMultipartPart},
}

type KeyDecodeStats struct {
	Migrated   int
	Collisions int
}

type escapedRecord struct {
	family     keyFamily
	sourceKey  []byte
	targetKey  []byte
	bucket     string
	escapedKey string
	key        string
	value      []byte
}

type keyDecodeBatch struct {
	db       *database.PebbleDB
	ops      []database.BatchOp
	pending  map[string]struct{}
	stats    *KeyDecodeStats
	collided map[string]bool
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
		collided := map[string]bool{}
		for _, family := range objectKeyFamilies {
			if err := migrateKeyFamily(db, family, &stats, collided); err != nil {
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

// MigrateEscapedSettingsKeys decodes the escaped keys of the object version and multipart upload
// records. A cluster replicates these as settings, so the batches it writes reach every node.
func MigrateEscapedSettingsKeys() (KeyDecodeStats, error) {
	var stats KeyDecodeStats

	db := database.LocalStore()
	if db == nil {
		return stats, ErrDatabaseClosed
	}

	collided := map[string]bool{}
	for _, family := range objectKeyFamilies {
		if family.prefix == metadataPrefix {
			continue
		}
		if err := migrateKeyFamily(db, family, &stats, collided); err != nil {
			return stats, fmt.Errorf("decode %s keys: %w", family.prefix, err)
		}
	}
	if err := clearKeyDecodeTargets(db); err != nil {
		return stats, fmt.Errorf("clear key decode progress: %w", err)
	}
	return stats, nil
}

// DecodedObjectKey returns the name of an object key that releases up to v0.15.0 stored
// percent-escaped.
func DecodedObjectKey(key string) (string, bool) {
	if !strings.Contains(key, "%") {
		return "", false
	}
	decoded, err := url.PathUnescape(key)
	if err != nil || decoded == key {
		return "", false
	}
	return decoded, true
}

func RewriteMetadataKey(raw []byte, key string) ([]byte, error) {
	return rewriteMetadataKey(raw, key)
}

func migrateKeyFamily(db *database.PebbleDB, family keyFamily, stats *KeyDecodeStats, collided map[string]bool) error {
	it, err := db.NewIteratorWithPrefix([]byte(family.prefix))
	if err != nil {
		return fmt.Errorf("open iterator: %w", err)
	}
	defer it.Close()

	batch := &keyDecodeBatch{db: db, pending: map[string]struct{}{}, stats: stats, collided: collided}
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

	decoded, ok := DecodedObjectKey(rawKey)
	if !ok {
		return escapedRecord{}, false
	}

	return escapedRecord{
		family:     family,
		sourceKey:  append([]byte(nil), pebbleKey...),
		targetKey:  []byte(family.prefix + bucket + "/" + decoded + suffix),
		bucket:     bucket,
		escapedKey: rawKey,
		key:        decoded,
	}, true
}

func (b *keyDecodeBatch) add(rec escapedRecord) error {
	objectID := rec.bucket + "/" + rec.escapedKey
	if b.collided[objectID] {
		b.stats.Collisions++
		return nil
	}

	value, err := rec.family.rewrite(rec.value, rec.key)
	if err != nil {
		return fmt.Errorf("rewrite %q: %w", rec.sourceKey, err)
	}

	found, err := b.targetExists(rec.targetKey)
	if err != nil {
		return err
	}

	if found {
		b.collided[objectID] = true
		b.stats.Collisions++
		log.Error().
			Str("escaped", string(rec.sourceKey)).
			Str("decoded", string(rec.targetKey)).
			Msg("Escaped and decoded object keys collide; both are kept, the escaped record stays under its literal name")
		return nil
	}

	b.ops = append(b.ops,
		database.BatchOp{Key: rec.targetKey, Value: value},
		database.BatchOp{Key: rec.sourceKey, Delete: true},
		database.BatchOp{Key: keyDecodeTargetMarker(rec.targetKey), Value: []byte{1}},
	)
	b.pending[string(rec.targetKey)] = struct{}{}
	b.stats.Migrated++
	return nil
}

func (b *keyDecodeBatch) targetExists(target []byte) (bool, error) {
	if _, ok := b.pending[string(target)]; ok {
		return true, nil
	}

	exists, err := b.db.Exist(target)
	if err != nil {
		return false, fmt.Errorf("read %q: %w", target, err)
	}
	return exists, nil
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

func rewriteMetadataKey(raw []byte, key string) ([]byte, error) {
	m, err := DecodeMetadata(raw)
	if err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}

	m.Key = key
	return encodeMetadata(m), nil
}

func rewriteMultipartHeaderKey(raw []byte, key string) ([]byte, error) {
	h, err := decodeMultipartHeader(raw)
	if err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}

	h.Key = key
	return encodeMultipartHeader(h), nil
}

func reencodeMultipartPart(raw []byte, _ string) ([]byte, error) {
	p, err := decodeMultipartPart(raw)
	if err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}

	return encodeMultipartPart(p), nil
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
