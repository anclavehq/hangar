package storage

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	versionPrefix = "version:"
	versionSep    = "\x00"
)

var ErrVersionNotFound = errors.New("version not found")

func versionKey(bucket, key, versionID string) []byte {
	return []byte(fmt.Sprintf("%s%s/%s%s%s", versionPrefix, bucket, key, versionSep, versionID))
}

func versionListPrefix(bucket, key string) []byte {
	return []byte(fmt.Sprintf("%s%s/%s%s", versionPrefix, bucket, key, versionSep))
}

func versionBucketPrefix(bucket string) []byte {
	return []byte(fmt.Sprintf("%s%s/", versionPrefix, bucket))
}

func StoreObjectVersion(bucket string, m *Metadatas) error {
	if m.VersionID == "" {
		return fmt.Errorf("version id required")
	}
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	if err := db.Put(versionKey(bucket, m.Key, m.VersionID), encodeMetadata(m)); err != nil {
		return fmt.Errorf("failed to store version: %w", err)
	}
	return nil
}

func GetObjectVersion(bucket, key, versionID string) (*Metadatas, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	data, err := db.Get(versionKey(bucket, key, versionID))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrVersionNotFound
		}
		return nil, fmt.Errorf("failed to read version: %w", err)
	}
	m, err := decodeBucketMetadata(bucket, data)
	if err != nil {
		return nil, fmt.Errorf("version %s/%s@%s: %w", bucket, key, versionID, err)
	}
	return m, nil
}

func ListObjectVersions(bucket, key string) ([]*Metadatas, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	prefix := versionListPrefix(bucket, key)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to iterate versions: %w", err)
	}
	defer iter.Close()

	var out []*Metadatas
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		m, err := decodeBucketMetadata(bucket, iter.Value())
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func HasOtherObjectVersions(bucket, key, versionID string) (bool, error) {
	db := database.LocalStore()
	if db == nil {
		return false, fmt.Errorf("database not initialized")
	}

	prefix := versionListPrefix(bucket, key)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return false, fmt.Errorf("iterate versions of %s/%s: %w", bucket, key, err)
	}
	defer iter.Close()

	own := versionKey(bucket, key, versionID)
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		if !bytes.Equal(iter.Key(), own) {
			return true, nil
		}
	}
	return false, nil
}

func DeleteObjectVersion(bucket, key, versionID string) (*Metadatas, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	k := versionKey(bucket, key, versionID)
	data, err := db.Get(k)
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrVersionNotFound
		}
		return nil, fmt.Errorf("failed to read version: %w", err)
	}
	m, err := decodeBucketMetadata(bucket, data)
	if err != nil {
		return nil, fmt.Errorf("version %s/%s@%s: %w", bucket, key, versionID, err)
	}
	if err := db.Delete(k); err != nil {
		return nil, fmt.Errorf("failed to delete version: %w", err)
	}
	return m, nil
}

func ScanObjectVersionGroups(bucket string, cursor []byte, limit int, visit func(versions []*Metadatas)) ([]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	prefix := versionBucketPrefix(bucket)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("iterate versions of %s: %w", bucket, err)
	}
	defer iter.Close()

	start := prefix
	if cursor != nil {
		start = cursor
	}

	var group []*Metadatas
	scanned := 0
	for iter.SeekGE(start); iter.Valid(); iter.Next() {
		k := iter.Key()
		if !bytes.HasPrefix(k, prefix) {
			break
		}

		m, err := decodeBucketMetadata(bucket, iter.Value())
		if err != nil {
			continue
		}

		if len(group) > 0 && m.Key != group[0].Key {
			visit(group)
			if scanned >= limit {
				return bytes.Clone(k), nil
			}
			group = nil
		}

		group = append(group, m)
		scanned++
	}

	if len(group) > 0 {
		visit(group)
	}
	return nil, nil
}

func ScanBucketVersions(bucket string) ([]*Metadatas, [][]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, nil, fmt.Errorf("database not initialized")
	}
	prefix := versionBucketPrefix(bucket)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to iterate versions: %w", err)
	}
	defer iter.Close()

	var metas []*Metadatas
	var keys [][]byte
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		m, err := decodeBucketMetadata(bucket, iter.Value())
		if err != nil {
			continue
		}
		metas = append(metas, m)
		keyCopy := make([]byte, len(iter.Key()))
		copy(keyCopy, iter.Key())
		keys = append(keys, keyCopy)
	}
	return metas, keys, nil
}
