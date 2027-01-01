package object

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/storage"
)

type DeleteObjectRequest struct {
	Bucket           string
	Key              string
	VersionID        string
	BypassGovernance bool
	IfMatch          string
	OnlyIf           func(current *storage.Metadatas) bool
	Initiator        DeleteInitiator
	Origin           events.OriginSource
	Replica          *ReplicaSource
}

type DeleteInitiator int

const (
	DeleteByRequest DeleteInitiator = iota
	DeleteByLifecycle
)

func (i DeleteInitiator) removedEvent() events.Name {
	if i == DeleteByLifecycle {
		return events.LifecycleExpirationDelete
	}
	return events.ObjectRemovedDelete
}

func (i DeleteInitiator) markerEvent() events.Name {
	if i == DeleteByLifecycle {
		return events.LifecycleExpirationDeleteMarker
	}
	return events.ObjectRemovedDeleteMarkerCreated
}

type DeleteObjectResponse struct {
	VersionID      string `json:"version_id,omitempty"`
	IsDeleteMarker bool   `json:"is_delete_marker,omitempty"`
}

var (
	ErrObjectNotFound             = errors.New("object not found")
	ErrPreconditionTargetNotFound = errors.New("object to check the precondition against does not exist")
)

func DeleteObject(req *DeleteObjectRequest) (*DeleteObjectResponse, error) {
	info, err := bucket.GetBucket(req.Bucket)
	if err != nil && !errors.Is(err, bucket.ErrBucketNotFound) {
		return nil, fmt.Errorf("load bucket %s before deleting %s: %w", req.Bucket, req.Key, err)
	}

	unlock, err := lockObjectKey(req.Bucket, req.Key)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if info, err = refreshEventSettings(req.Bucket, info); err != nil {
		return nil, err
	}

	current, err := currentObject(req.Bucket, req.Key)
	if err != nil {
		return nil, err
	}

	if err := checkDeleteIfMatch(req.IfMatch, current); err != nil {
		return nil, err
	}

	if req.OnlyIf != nil && !req.OnlyIf(current) {
		return nil, ErrPreconditionFailed
	}

	if req.VersionID != "" {
		return deleteVersion(req, info, current)
	}

	switch info.Versioning() {
	case bucket.VersioningActive:
		if req.Replica != nil {
			return writeReplicaDeleteMarker(req, info, current)
		}
		return writeDeleteMarker(req, info, newVersionID(), legacyNullVersion(current))
	case bucket.VersioningSuspended:
		replaced, err := nullVersion(req.Bucket, req.Key, current)
		if err != nil {
			return nil, err
		}
		if blocked := RetentionBlocks(replaced, req.BypassGovernance, time.Now().UnixMilli()); blocked != nil {
			return nil, blocked
		}
		return writeDeleteMarker(req, info, NullVersionID, nil)
	}

	if current == nil {
		return nil, ErrObjectNotFound
	}
	if blocked := RetentionBlocks(current, req.BypassGovernance, time.Now().UnixMilli()); blocked != nil {
		return nil, blocked
	}

	pending, err := prepareEvent(info, req.Bucket, &storage.Metadatas{Key: req.Key}, req.Initiator.removedEvent(), req.Origin)
	if err != nil {
		return nil, err
	}
	defer pending.Release()

	removal := storage.VersionRemoval{Bucket: req.Bucket, Key: req.Key, DropCurrent: true, Events: pending.Ops()}
	if err := storage.RemoveObjectVersion(removal); err != nil {
		return nil, fmt.Errorf("failed to delete object: %w", err)
	}
	return &DeleteObjectResponse{}, nil
}

func checkDeleteIfMatch(ifMatch string, current *storage.Metadatas) error {
	if ifMatch == "" {
		return nil
	}

	if current == nil {
		return ErrPreconditionTargetNotFound
	}

	if current.IsDeleteMarker || !etagAnyMatch(ifMatch, stripETagQuotes(current.ETag)) {
		return ErrPreconditionFailed
	}
	return nil
}

func writeDeleteMarker(req *DeleteObjectRequest, info *bucket.BucketInfo, versionID string, archive *storage.Metadatas) (*DeleteObjectResponse, error) {
	marker := &storage.Metadatas{
		Key:            req.Key,
		VersionID:      versionID,
		IsDeleteMarker: true,
		CreatedAt:      nowMillis(),
	}

	if err := markReplicationPending(info, req.Bucket, marker); err != nil {
		return nil, err
	}

	commit := storage.ObjectCommit{Bucket: req.Bucket, Current: marker}
	if archive != nil {
		commit.ArchiveVersions = []*storage.Metadatas{archive}
	}
	return commitDeleteMarker(req, info, marker, commit)
}

func writeReplicaDeleteMarker(req *DeleteObjectRequest, info *bucket.BucketInfo, current *storage.Metadatas) (*DeleteObjectResponse, error) {
	marker := &storage.Metadatas{Key: req.Key, IsDeleteMarker: true}
	req.Replica.stamp(marker)

	existing, err := replicaTarget(req.Bucket, marker, current)
	if err != nil {
		return nil, err
	}
	if blocked := RetentionBlocks(existing, false, time.Now().UnixMilli()); blocked != nil {
		return nil, blocked
	}

	commit := storage.ObjectCommit{Bucket: req.Bucket, Current: marker}
	if legacy := legacyNullVersion(current); legacy != nil {
		commit.ArchiveVersions = []*storage.Metadatas{legacy}
	}
	placeReplica(&commit, current, marker)

	res, err := commitDeleteMarker(req, info, marker, commit)
	if err != nil {
		return nil, err
	}
	clearReplicaPendingDeletes(info, req.Bucket, marker)
	return res, nil
}

func commitDeleteMarker(req *DeleteObjectRequest, info *bucket.BucketInfo, marker *storage.Metadatas, commit storage.ObjectCommit) (*DeleteObjectResponse, error) {
	pending, err := prepareEvent(info, req.Bucket, marker, req.Initiator.markerEvent(), req.Origin)
	if err != nil {
		return nil, err
	}
	defer pending.Release()
	commit.Events = pending.Ops()

	if err := storage.CommitObject(commit); err != nil {
		return nil, fmt.Errorf("failed to store delete marker: %w", err)
	}
	return &DeleteObjectResponse{VersionID: marker.VersionID, IsDeleteMarker: true}, nil
}

// afterPendingDeletesRead lets tests hold a version deletion between reading the replication rules
// and committing, the window a rule change must wait for.
var afterPendingDeletesRead func()

func deleteVersion(req *DeleteObjectRequest, info *bucket.BucketInfo, current *storage.Metadatas) (*DeleteObjectResponse, error) {
	target, err := lookupVersion(req.Bucket, req.Key, req.VersionID, current)
	if errors.Is(err, storage.ErrVersionNotFound) {
		return nil, ErrObjectNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load version %s of %s/%s: %w", req.VersionID, req.Bucket, req.Key, err)
	}

	if blocked := RetentionBlocks(target, req.BypassGovernance, time.Now().UnixMilli()); blocked != nil {
		return nil, blocked
	}

	pending, err := prepareEvent(info, req.Bucket, target, req.Initiator.removedEvent(), req.Origin)
	if err != nil {
		return nil, err
	}
	defer pending.Release()

	pendingDeletes, err := pendingVersionDeletes(info, req.Bucket, target)
	if err != nil {
		return nil, err
	}
	if afterPendingDeletesRead != nil {
		afterPendingDeletesRead()
	}

	removal := storage.VersionRemoval{Bucket: req.Bucket, Key: req.Key, VersionID: target.VersionID, Events: slices.Concat(pending.Ops(), pendingDeletes.Ops())}

	if current != nil && current.VersionID == target.VersionID {
		versions, err := storage.ListObjectVersions(req.Bucket, req.Key)
		if err != nil {
			return nil, fmt.Errorf("list versions of %s/%s: %w", req.Bucket, req.Key, err)
		}
		removal.Promote = newestVersion(versions, target.VersionID)
		removal.DropCurrent = removal.Promote == nil
	}

	if err := pendingDeletes.Commit(func() error { return storage.RemoveObjectVersion(removal) }); err != nil {
		return nil, err
	}

	return &DeleteObjectResponse{VersionID: req.VersionID, IsDeleteMarker: target.IsDeleteMarker}, nil
}
