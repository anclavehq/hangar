package object

import (
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	NullVersionID = "null"

	objectKeyLockStripes = 256
)

var ErrPreconditionFailed = errors.New("precondition failed")

var objectKeyLocks [objectKeyLockStripes]sync.Mutex

func lockObjectKey(bucketName, key string) (func(), error) {
	unlockCluster, err := storage.LockObjectKey(bucketName, key)
	if err != nil {
		return nil, err
	}

	h := fnv.New32a()
	h.Write([]byte(bucketName))
	h.Write([]byte{0})
	h.Write([]byte(key))
	mu := &objectKeyLocks[h.Sum32()%objectKeyLockStripes]
	mu.Lock()
	return func() {
		mu.Unlock()
		unlockCluster()
	}, nil
}

// AwaitInflightCommits returns once every object commit that started before the call has finished,
// so a caller that just changed a bucket's event settings knows no commit still runs on the old ones.
func AwaitInflightCommits() {
	for i := range objectKeyLocks {
		objectKeyLocks[i].Lock()
		objectKeyLocks[i].Unlock() //nolint:staticcheck // the lock is a barrier: taking it waits for the commits that hold it
	}
}

func refreshEventSettings(bucketName string, info *bucket.BucketInfo) (*bucket.BucketInfo, error) {
	if info == nil || info.EventSettingsCurrent() {
		return info, nil
	}

	fresh, err := bucket.GetBucket(bucketName)
	if err != nil {
		return nil, fmt.Errorf("reload bucket %s before commit: %w", bucketName, err)
	}
	return fresh, nil
}

type WriteConditions struct {
	IfMatch     string
	IfNoneMatch string
}

func (w WriteConditions) check(current *storage.Metadatas) error {
	exists := current != nil && !current.IsDeleteMarker

	if w.IfMatch != "" && (!exists || !etagAnyMatch(w.IfMatch, stripETagQuotes(current.ETag))) {
		return ErrPreconditionFailed
	}
	if w.IfNoneMatch != "" && exists && etagAnyMatch(w.IfNoneMatch, stripETagQuotes(current.ETag)) {
		return ErrPreconditionFailed
	}
	return nil
}

type objectWrite struct {
	bucket          string
	info            *bucket.BucketInfo
	object          *storage.Metadatas
	inline          *storage.InlinePayload
	conditions      WriteConditions
	completedUpload *storage.UploadRef
	event           events.Name
	origin          events.OriginSource
	replica         *ReplicaSource
}

func commitObjectWrite(w objectWrite) error {
	unlock, err := lockObjectKey(w.bucket, w.object.Key)
	if err != nil {
		return err
	}
	defer unlock()

	info, err := refreshEventSettings(w.bucket, w.info)
	if err != nil {
		return err
	}
	w.info = info

	current, err := currentObject(w.bucket, w.object.Key)
	if err != nil {
		return err
	}

	if err := w.conditions.check(current); err != nil {
		return err
	}

	commit := storage.ObjectCommit{Bucket: w.bucket, Current: w.object, CompletedUpload: w.completedUpload, Inline: w.inline}

	var replaced *storage.Metadatas
	switch w.info.Versioning() {
	case bucket.VersioningActive:
		w.object.VersionID = newVersionID()
		if legacy := legacyNullVersion(current); legacy != nil {
			commit.ArchiveVersions = []*storage.Metadatas{legacy}
		}
		if w.replica != nil {
			w.replica.stamp(w.object)
			existing, err := replicaTarget(w.bucket, w.object, current)
			if err != nil {
				return err
			}
			if blocked := RetentionBlocks(existing, false, time.Now().UnixMilli()); blocked != nil {
				if !sameReplica(existing, w.object) {
					return blocked
				}
				return w.discardResentReplica()
			}
			placeReplica(&commit, current, w.object)
		}
	case bucket.VersioningSuspended:
		w.object.VersionID = NullVersionID
		if replaced, err = nullVersion(w.bucket, w.object.Key, current); err != nil {
			return err
		}
	default:
		w.object.VersionID = ""
		replaced = current
	}

	if w.replica == nil {
		if err := markReplicationPending(w.info, w.bucket, w.object); err != nil {
			return err
		}
	}

	if w.info != nil && w.info.ObjectLockEnabled {
		if blocked := RetentionBlocks(replaced, false, time.Now().UnixMilli()); blocked != nil {
			return blocked
		}
		if err := applyDefaultRetention(w.bucket, w.object); err != nil {
			return err
		}
	}

	pending, err := prepareEvent(w.info, w.bucket, w.object, w.event, w.origin)
	if err != nil {
		return err
	}
	defer pending.Release()
	commit.Events = pending.Ops()

	if err := storage.CommitObject(commit); err != nil {
		return fmt.Errorf("commit %s/%s: %w", w.bucket, w.object.Key, err)
	}
	if w.replica != nil {
		clearReplicaPendingDeletes(w.info, w.bucket, w.object)
	}
	return nil
}

func prepareEvent(info *bucket.BucketInfo, bucketName string, m *storage.Metadatas, name events.Name, origin events.OriginSource) (*events.Pending, error) {
	if info == nil || !info.EmitEvents {
		return nil, nil
	}

	rec := events.Record{
		Bucket:    bucketName,
		Key:       m.Key,
		VersionID: m.VersionID,
		Name:      name,
		TimeMilli: time.Now().UnixMilli(),
	}
	if name.IsCreation() {
		rec.Size = m.Size
		rec.ETag = stripETagQuotes(m.ETag)
	}
	rec.SetOrigin(origin)

	pending, err := events.Prepare(rec)
	if err != nil {
		return nil, fmt.Errorf("prepare %s event for %s/%s: %w", name, bucketName, m.Key, err)
	}
	return pending, nil
}

func applyDefaultRetention(bucketName string, m *storage.Metadatas) error {
	if m.ObjectLockMode != "" {
		return nil
	}

	applied, err := ApplyDefaultRetentionIfMissing(bucketName, nil)
	if err != nil {
		return fmt.Errorf("default retention for %s/%s: %w", bucketName, m.Key, err)
	}
	if applied == nil {
		return nil
	}

	m.ObjectLockMode = applied.Mode
	m.ObjectLockRetainUntilMilli = applied.RetainUntilMilli
	return nil
}

func currentObject(bucketName, key string) (*storage.Metadatas, error) {
	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if errors.Is(err, storage.ErrMetadataNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load current %s/%s: %w", bucketName, key, err)
	}
	return m, nil
}

func legacyNullVersion(current *storage.Metadatas) *storage.Metadatas {
	if current == nil || current.VersionID != "" || current.IsDeleteMarker {
		return nil
	}
	archived := *current
	archived.VersionID = NullVersionID
	return &archived
}

func nullVersion(bucketName, key string, current *storage.Metadatas) (*storage.Metadatas, error) {
	if current != nil && current.VersionID == "" {
		return current, nil
	}

	v, err := storage.GetObjectVersion(bucketName, key, NullVersionID)
	if errors.Is(err, storage.ErrVersionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load null version %s/%s: %w", bucketName, key, err)
	}
	return v, nil
}

func lookupVersion(bucketName, key, versionID string, current *storage.Metadatas) (*storage.Metadatas, error) {
	if versionID == NullVersionID && current != nil && current.VersionID == "" {
		return current, nil
	}
	return storage.GetObjectVersion(bucketName, key, versionID)
}

func newestVersion(versions []*storage.Metadatas, excludedID string) *storage.Metadatas {
	remaining := make([]*storage.Metadatas, 0, len(versions))
	for _, v := range versions {
		if v.VersionID != excludedID {
			remaining = append(remaining, v)
		}
	}
	if len(remaining) == 0 {
		return nil
	}

	sort.SliceStable(remaining, func(i, j int) bool {
		if remaining[i].CreatedAt != remaining[j].CreatedAt {
			return remaining[i].CreatedAt > remaining[j].CreatedAt
		}
		return remaining[i].VersionID > remaining[j].VersionID
	})
	return remaining[0]
}
