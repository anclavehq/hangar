package bucket

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/sowahq/hangar/internal/database"
)

// PendingVersionDelete is a permanent version deletion not yet acknowledged by a target. It is
// written with the deletion itself, so the deletion can be sent again once the version is gone.
type PendingVersionDelete struct {
	Key       string `json:"-"`
	VersionID string `json:"-"`
	CreatedAt int64  `json:"created_at"`
	Attempts  int64  `json:"attempts,omitempty"`
	RetryAt   int64  `json:"retry_at,omitempty"`
}

const pendingDeleteSeparator = 0x00

var pendingDeletesMu sync.Mutex

func pendingDeletesPrefix(bucket string) []byte {
	return []byte("repldel:" + bucket + "/")
}

func pendingDeletesTargetPrefix(bucket, targetID string) []byte {
	return append(pendingDeletesPrefix(bucket), targetID+"/"...)
}

func pendingDeleteKey(bucket, targetID, key, versionID string) []byte {
	k := append(pendingDeletesTargetPrefix(bucket, targetID), key...)
	k = append(k, pendingDeleteSeparator)
	return append(k, versionID...)
}

func PendingVersionDeleteOp(bucket, targetID, key, versionID string, createdAt int64) (database.BatchOp, error) {
	raw, err := json.Marshal(PendingVersionDelete{CreatedAt: createdAt})
	if err != nil {
		return database.BatchOp{}, fmt.Errorf("encode pending delete of %s/%s@%s: %w", bucket, key, versionID, err)
	}
	return database.BatchOp{Key: pendingDeleteKey(bucket, targetID, key, versionID), Value: raw}, nil
}

// ClearPendingVersionDeleteOps drops, for every target of the bucket, the pending deletion of a
// version that exists again on the source.
func ClearPendingVersionDeleteOps(bucket, key, versionID string) ([]database.BatchOp, error) {
	targets, err := ListRemoteTargets(bucket)
	if err != nil {
		return nil, err
	}

	ops := make([]database.BatchOp, 0, len(targets))
	for _, t := range targets {
		ops = append(ops, database.BatchOp{Key: pendingDeleteKey(bucket, t.ID, key, versionID), Delete: true})
	}
	return ops, nil
}

func parsePendingDelete(prefix, k, value []byte) (PendingVersionDelete, error) {
	var pending PendingVersionDelete
	if err := json.Unmarshal(value, &pending); err != nil {
		return pending, fmt.Errorf("decode pending delete %q: %w", k, err)
	}

	rest := k[len(prefix):]
	sep := bytes.LastIndexByte(rest, pendingDeleteSeparator)
	if sep < 0 {
		return pending, fmt.Errorf("malformed pending delete key %q", k)
	}
	pending.Key, pending.VersionID = string(rest[:sep]), string(rest[sep+1:])
	return pending, nil
}

// ScanPendingVersionDeletes visits up to limit pending deletions of the target, starting at cursor,
// and returns the cursor of the next one, or nil once every one was visited.
func ScanPendingVersionDeletes(bucket, targetID string, cursor []byte, limit int, visit func(PendingVersionDelete)) ([]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	prefix := pendingDeletesTargetPrefix(bucket, targetID)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("iterate pending deletes of %s to %s: %w", bucket, targetID, err)
	}
	defer iter.Close()

	start := prefix
	if bytes.HasPrefix(cursor, prefix) {
		start = cursor
	}

	visited := 0
	for iter.SeekGE(start); iter.Valid(); iter.Next() {
		if visited >= limit {
			return bytes.Clone(iter.Key()), nil
		}

		pending, err := parsePendingDelete(prefix, iter.Key(), iter.Value())
		if err != nil {
			return nil, err
		}
		visit(pending)
		visited++
	}
	return nil, iter.Error()
}

func CountPendingVersionDeletes(bucket, targetID string) (uint64, error) {
	db := database.LocalStore()
	if db == nil {
		return 0, fmt.Errorf("database not initialized")
	}

	iter, err := db.NewIteratorWithPrefix(pendingDeletesTargetPrefix(bucket, targetID))
	if err != nil {
		return 0, fmt.Errorf("count pending deletes of %s to %s: %w", bucket, targetID, err)
	}
	defer iter.Close()

	var count uint64
	for iter.First(); iter.Valid(); iter.Next() {
		count++
	}
	return count, iter.Error()
}

func GetPendingVersionDelete(bucket, targetID, key, versionID string) (PendingVersionDelete, bool, error) {
	db := database.LocalStore()
	if db == nil {
		return PendingVersionDelete{}, false, fmt.Errorf("database not initialized")
	}
	return getPendingVersionDelete(db, bucket, targetID, key, versionID)
}

func getPendingVersionDelete(db *database.PebbleDB, bucket, targetID, key, versionID string) (PendingVersionDelete, bool, error) {
	raw, err := db.Get(pendingDeleteKey(bucket, targetID, key, versionID))
	if errors.Is(err, pebble.ErrNotFound) {
		return PendingVersionDelete{}, false, nil
	}
	if err != nil {
		return PendingVersionDelete{}, false, fmt.Errorf("load pending delete of %s/%s@%s: %w", bucket, key, versionID, err)
	}

	pending := PendingVersionDelete{Key: key, VersionID: versionID}
	if err := json.Unmarshal(raw, &pending); err != nil {
		return PendingVersionDelete{}, false, fmt.Errorf("decode pending delete of %s/%s@%s: %w", bucket, key, versionID, err)
	}
	return pending, true, nil
}

// RecordPendingVersionDeleteFailure counts a failed attempt and stores, from retryAt and the attempt
// count, the earliest time at which a heal pass sends the deletion again. A deletion acknowledged
// in the meantime stays acknowledged.
func RecordPendingVersionDeleteFailure(bucket, targetID, key, versionID string, retryAt func(attempts int64) time.Time) error {
	pendingDeletesMu.Lock()
	defer pendingDeletesMu.Unlock()

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	pending, ok, err := getPendingVersionDelete(db, bucket, targetID, key, versionID)
	if err != nil || !ok {
		return err
	}

	pending.Attempts++
	pending.RetryAt = retryAt(pending.Attempts).UnixMilli()
	raw, err := json.Marshal(pending)
	if err != nil {
		return fmt.Errorf("encode pending delete of %s/%s@%s: %w", bucket, key, versionID, err)
	}
	if err := db.Put(pendingDeleteKey(bucket, targetID, key, versionID), raw); err != nil {
		return fmt.Errorf("record failed delete of %s/%s@%s to %s: %w", bucket, key, versionID, targetID, err)
	}
	return nil
}

func ClearPendingVersionDelete(bucket, targetID, key, versionID string) error {
	pendingDeletesMu.Lock()
	defer pendingDeletesMu.Unlock()

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	if err := db.Delete(pendingDeleteKey(bucket, targetID, key, versionID)); err != nil {
		return fmt.Errorf("clear pending delete of %s/%s@%s to %s: %w", bucket, key, versionID, targetID, err)
	}
	return nil
}

// ForgetPendingVersionDeletes drops every pending deletion of the bucket to the target.
func ForgetPendingVersionDeletes(bucket, targetID string) error {
	pendingDeletesMu.Lock()
	defer pendingDeletesMu.Unlock()

	ops, err := pendingDeleteRemovals(pendingDeletesTargetPrefix(bucket, targetID), func([]byte) bool { return true })
	if err != nil {
		return err
	}

	db := database.LocalStore()
	if err := db.ApplyBatch(ops); err != nil {
		return fmt.Errorf("drop pending deletes of %s to %s: %w", bucket, targetID, err)
	}
	return nil
}

// pendingDeleteRemovals lists the deletion ops of the pending deletes under prefix that drop
// accepts, given the key with the prefix cut off.
func pendingDeleteRemovals(prefix []byte, drop func(rest []byte) bool) ([]database.BatchOp, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("iterate pending deletes under %q: %w", prefix, err)
	}
	defer iter.Close()

	var ops []database.BatchOp
	for iter.First(); iter.Valid(); iter.Next() {
		if drop(iter.Key()[len(prefix):]) {
			ops = append(ops, database.BatchOp{Key: bytes.Clone(iter.Key()), Delete: true})
		}
	}
	return ops, iter.Error()
}

func bucketPendingDeleteRemovals(bucket string) ([]database.BatchOp, error) {
	return pendingDeleteRemovals(pendingDeletesPrefix(bucket), func([]byte) bool { return true })
}

func unusedTargetPendingDeleteRemovals(bucket string, kept []string) ([]database.BatchOp, error) {
	return pendingDeleteRemovals(pendingDeletesPrefix(bucket), func(rest []byte) bool {
		targetID, _, _ := bytes.Cut(rest, []byte("/"))
		return !slices.Contains(kept, string(targetID))
	})
}
