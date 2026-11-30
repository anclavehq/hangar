package bucket

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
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

const (
	pendingDeletesRoot     = "repldel:"
	pendingDeleteSeparator = 0x00
	pendingDeleteStripes   = 64
)

// Every change to the pending deletes of a bucket, and to their count, runs under the stripe of
// that bucket, so the in-memory counts stay equal to what is stored.
var pendingDeleteLocks [pendingDeleteStripes]sync.Mutex

func lockPendingDeletes(bucket string) func() {
	h := fnv.New32a()
	h.Write([]byte(bucket))
	mu := &pendingDeleteLocks[h.Sum32()%pendingDeleteStripes]
	mu.Lock()
	return mu.Unlock
}

type pendingDeleteTarget struct {
	bucket   string
	targetID string
}

var (
	pendingDeleteCountsMu sync.Mutex
	pendingDeleteCounts   = map[pendingDeleteTarget]uint64{}
)

func adjustPendingDeleteCount(bucket, targetID string, delta int) {
	pendingDeleteCountsMu.Lock()
	defer pendingDeleteCountsMu.Unlock()

	t := pendingDeleteTarget{bucket: bucket, targetID: targetID}
	count, tracked := pendingDeleteCounts[t]
	if !tracked {
		return
	}
	pendingDeleteCounts[t] = uint64(max(int(count)+delta, 0))
}

func forgetPendingDeleteCounts(bucket string, targetIDs ...string) {
	pendingDeleteCountsMu.Lock()
	defer pendingDeleteCountsMu.Unlock()

	for t := range pendingDeleteCounts {
		if t.bucket == bucket && (len(targetIDs) == 0 || slices.Contains(targetIDs, t.targetID)) {
			delete(pendingDeleteCounts, t)
		}
	}
}

// TrackPendingVersionDeletes counts the stored pending deletes of the target once, then keeps the
// count up to date as they are written and cleared.
func TrackPendingVersionDeletes(bucket, targetID string) error {
	unlock := lockPendingDeletes(bucket)
	defer unlock()

	count, err := CountPendingVersionDeletes(bucket, targetID)
	if err != nil {
		return err
	}

	pendingDeleteCountsMu.Lock()
	defer pendingDeleteCountsMu.Unlock()
	pendingDeleteCounts[pendingDeleteTarget{bucket: bucket, targetID: targetID}] = count
	return nil
}

func PendingVersionDeleteCount(bucket, targetID string) uint64 {
	pendingDeleteCountsMu.Lock()
	defer pendingDeleteCountsMu.Unlock()
	return pendingDeleteCounts[pendingDeleteTarget{bucket: bucket, targetID: targetID}]
}

func pendingDeletesPrefix(bucket string) []byte {
	return []byte(pendingDeletesRoot + bucket + "/")
}

func pendingDeletesTargetPrefix(bucket, targetID string) []byte {
	return append(pendingDeletesPrefix(bucket), targetID+"/"...)
}

func pendingDeleteKey(bucket, targetID, key, versionID string) []byte {
	k := append(pendingDeletesTargetPrefix(bucket, targetID), key...)
	k = append(k, pendingDeleteSeparator)
	return append(k, versionID...)
}

// VersionDeleteRecords are the pending deletes of one version deletion, committed in its batch.
type VersionDeleteRecords struct {
	bucket    string
	key       string
	versionID string
	targetIDs []string
	ops       []database.BatchOp
}

func NewVersionDeleteRecords(bucket, key, versionID string, targetIDs []string, createdAt int64) (*VersionDeleteRecords, error) {
	if len(targetIDs) == 0 {
		return nil, nil
	}

	raw, err := json.Marshal(PendingVersionDelete{CreatedAt: createdAt})
	if err != nil {
		return nil, fmt.Errorf("encode pending delete of %s/%s@%s: %w", bucket, key, versionID, err)
	}

	r := &VersionDeleteRecords{bucket: bucket, key: key, versionID: versionID, targetIDs: targetIDs}
	for _, id := range targetIDs {
		r.ops = append(r.ops, database.BatchOp{Key: pendingDeleteKey(bucket, id, key, versionID), Value: raw})
	}
	return r, nil
}

func (r *VersionDeleteRecords) Ops() []database.BatchOp {
	if r == nil {
		return nil
	}
	return r.ops
}

// Commit runs commit, which must write Ops, and counts the pending deletes it added.
func (r *VersionDeleteRecords) Commit(commit func() error) error {
	if r == nil {
		return commit()
	}

	unlock := lockPendingDeletes(r.bucket)
	defer unlock()

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	var added []string
	for _, id := range r.targetIDs {
		exists, err := db.Exist(pendingDeleteKey(r.bucket, id, r.key, r.versionID))
		if err != nil {
			return fmt.Errorf("check pending delete of %s/%s@%s: %w", r.bucket, r.key, r.versionID, err)
		}
		if !exists {
			added = append(added, id)
		}
	}

	if err := commit(); err != nil {
		return err
	}
	for _, id := range added {
		adjustPendingDeleteCount(r.bucket, id, 1)
	}
	return nil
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

// CountPendingVersionDeletes counts the stored pending deletes of the target with a full scan.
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

// PendingVersionDeleteBuckets lists the buckets that hold pending deletes, including buckets that
// no longer exist.
func PendingVersionDeleteBuckets() ([]string, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	root := []byte(pendingDeletesRoot)
	iter, err := db.NewIteratorWithPrefix(root)
	if err != nil {
		return nil, fmt.Errorf("iterate pending deletes: %w", err)
	}
	defer iter.Close()

	var names []string
	for valid := iter.First(); valid; {
		name, _, _ := bytes.Cut(iter.Key()[len(root):], []byte("/"))
		names = append(names, string(name))
		valid = iter.SeekGE(append([]byte(pendingDeletesRoot+string(name)), '/'+1))
	}
	return names, iter.Error()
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
	unlock := lockPendingDeletes(bucket)
	defer unlock()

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
	unlock := lockPendingDeletes(bucket)
	defer unlock()
	return clearPendingVersionDeleteLocked(bucket, targetID, key, versionID)
}

func clearPendingVersionDeleteLocked(bucket, targetID, key, versionID string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	k := pendingDeleteKey(bucket, targetID, key, versionID)
	exists, err := db.Exist(k)
	if err != nil {
		return fmt.Errorf("check pending delete of %s/%s@%s to %s: %w", bucket, key, versionID, targetID, err)
	}
	if !exists {
		return nil
	}

	if err := db.Delete(k); err != nil {
		return fmt.Errorf("clear pending delete of %s/%s@%s to %s: %w", bucket, key, versionID, targetID, err)
	}
	adjustPendingDeleteCount(bucket, targetID, -1)
	return nil
}

// ClearPendingVersionDeletesOf drops, for every target of the bucket, the pending deletion of a
// version that exists again on the source.
func ClearPendingVersionDeletesOf(bucket, key, versionID string) error {
	targets, err := ListRemoteTargets(bucket)
	if err != nil {
		return err
	}

	unlock := lockPendingDeletes(bucket)
	defer unlock()

	for _, t := range targets {
		if err := clearPendingVersionDeleteLocked(bucket, t.ID, key, versionID); err != nil {
			return err
		}
	}
	return nil
}

// ForgetPendingVersionDeletes drops every pending deletion of the bucket to the target and stops
// counting them.
func ForgetPendingVersionDeletes(bucket, targetID string) error {
	unlock := lockPendingDeletes(bucket)
	defer unlock()

	if _, err := removePendingDeletes(bucket, func(id string) bool { return id == targetID }); err != nil {
		return fmt.Errorf("drop pending deletes of %s to %s: %w", bucket, targetID, err)
	}
	forgetPendingDeleteCounts(bucket, targetID)
	return nil
}

// SweepPendingVersionDeletes drops the pending deletes of the bucket to every target outside kept.
func SweepPendingVersionDeletes(bucket string, kept []string) error {
	unlock := lockPendingDeletes(bucket)
	defer unlock()

	removed, err := removePendingDeletes(bucket, func(id string) bool { return !slices.Contains(kept, id) })
	if err != nil {
		return fmt.Errorf("sweep pending deletes of %s: %w", bucket, err)
	}
	for id, n := range removed {
		adjustPendingDeleteCount(bucket, id, -n)
	}
	return nil
}

func removePendingDeletes(bucket string, drop func(targetID string) bool) (map[string]int, error) {
	ops, removed, err := pendingDeleteRemovals(bucket, drop)
	if err != nil {
		return nil, err
	}
	if err := database.LocalStore().ApplyBatch(ops); err != nil {
		return nil, err
	}
	return removed, nil
}

// pendingDeleteRemovals lists the deletion ops of the pending deletes of the bucket to the targets
// drop accepts, with the number removed per target.
func pendingDeleteRemovals(bucket string, drop func(targetID string) bool) ([]database.BatchOp, map[string]int, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, nil, fmt.Errorf("database not initialized")
	}

	prefix := pendingDeletesPrefix(bucket)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, nil, fmt.Errorf("iterate pending deletes of %s: %w", bucket, err)
	}
	defer iter.Close()

	var ops []database.BatchOp
	removed := map[string]int{}
	for iter.First(); iter.Valid(); iter.Next() {
		targetID, _, _ := bytes.Cut(iter.Key()[len(prefix):], []byte("/"))
		if !drop(string(targetID)) {
			continue
		}
		ops = append(ops, database.BatchOp{Key: bytes.Clone(iter.Key()), Delete: true})
		removed[string(targetID)]++
	}
	return ops, removed, iter.Error()
}
