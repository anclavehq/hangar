package cluster

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/storage"
)

const (
	escapedKeysMigratedKey = "clustermigration:object-key-decode"
	escapedKeysRetryEvery  = time.Minute
)

// RunEscapedKeyMigration renames, on the leader, the objects that releases up to v0.15.0 stored
// under their percent-escaped key, through the cluster stores so every copy follows. It retries
// every minute until a pass completes, then records it for the whole cluster.
func (r *Runtime) RunEscapedKeyMigration(ctx context.Context) {
	if r.usage == nil {
		return
	}
	ticker := time.NewTicker(escapedKeysRetryEvery)
	defer ticker.Stop()
	for {
		done, err := r.usage.db.Exist([]byte(escapedKeysMigratedKey))
		switch {
		case err != nil:
			log.Warn().Err(err).Msg("Failed to read whether escaped object keys were migrated.")
		case done:
			return
		case r.Cluster.IsGCLeader() && r.Cluster.MetadataSettled():
			if err := r.migrateEscapedKeys(); err != nil {
				log.Warn().Err(err).Msg("Escaped object key migration failed; retrying in a minute.")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runtime) migrateEscapedKeys() error {
	settings, err := storage.MigrateEscapedSettingsKeys()
	if err != nil {
		return err
	}

	buckets, err := r.usage.buckets()
	if err != nil {
		return err
	}
	store := NewClusteredMetadataStore(r)
	renamed, collisions := 0, 0
	for _, bucket := range buckets {
		escaped, err := store.escapedKeys(bucket)
		if err != nil {
			return err
		}
		for _, key := range escaped {
			moved, err := store.renameEscapedKey(bucket, key)
			if err != nil {
				return err
			}
			if moved {
				renamed++
			} else {
				collisions++
			}
		}
	}

	if err := r.usage.db.Put([]byte(escapedKeysMigratedKey), []byte{1}); err != nil {
		return fmt.Errorf("record the escaped key migration: %w", err)
	}
	if renamed+collisions+settings.Migrated+settings.Collisions > 0 {
		log.Info().Int("objects", renamed).Int("records", settings.Migrated).Int("collisions", collisions+settings.Collisions).Msg("Decoded legacy percent-escaped object keys across the cluster.")
	}
	return nil
}

func (s *ClusteredMetadataStore) escapedKeys(bucket string) ([]string, error) {
	prefix := storage.BucketMetadataPrefix(bucket)
	var keys []string
	err := s.ListRaw(prefix, "", func(key, _ []byte) bool {
		name := strings.TrimPrefix(string(key), prefix)
		if _, ok := storage.DecodedObjectKey(name); ok {
			keys = append(keys, name)
		}
		return true
	})
	if err != nil {
		return nil, fmt.Errorf("list escaped keys of %s: %w", bucket, err)
	}
	return keys, nil
}

// renameEscapedKey moves the record of an escaped key to its decoded name under the leases of both
// names. A decoded name already in use keeps both records, the escaped one under its literal name.
func (s *ClusteredMetadataStore) renameEscapedKey(bucket, escaped string) (bool, error) {
	decoded, _ := storage.DecodedObjectKey(escaped)

	unlockDecoded, err := s.LockKey(bucket, decoded)
	if err != nil {
		return false, err
	}
	defer unlockDecoded()
	unlockEscaped, err := s.LockKey(bucket, escaped)
	if err != nil {
		return false, err
	}
	defer unlockEscaped()

	raw, err := s.GetRaw(bucket, escaped)
	if errors.Is(err, pebble.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s/%s: %w", bucket, escaped, err)
	}
	if _, err := s.GetRaw(bucket, decoded); err == nil {
		log.Error().Str("bucket", bucket).Str("escaped", escaped).Str("decoded", decoded).Msg("Escaped and decoded object keys collide; both are kept, the escaped record stays under its literal name.")
		return false, nil
	} else if !errors.Is(err, pebble.ErrNotFound) {
		return false, fmt.Errorf("read %s/%s: %w", bucket, decoded, err)
	}

	rewritten, err := storage.RewriteMetadataKey(raw, decoded)
	if err != nil {
		return false, fmt.Errorf("rewrite %s/%s: %w", bucket, escaped, err)
	}
	if err := s.PutRaw(bucket, decoded, rewritten); err != nil {
		return false, err
	}
	if _, err := s.DeleteRaw(bucket, escaped); err != nil && !errors.Is(err, pebble.ErrNotFound) {
		return false, err
	}
	return true, nil
}
