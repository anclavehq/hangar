package object

import (
	"errors"
	"fmt"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/storage"
)

type DeleteObjectRequest struct {
	Bucket           string
	Key              string
	VersionID        string
	BypassGovernance bool
	IfMatch          string
	OnlyIf           func(current *storage.Metadatas) bool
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

	unlock := lockObjectKey(req.Bucket, req.Key)
	defer unlock()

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
		return deleteVersion(req, current)
	}

	switch info.Versioning() {
	case bucket.VersioningActive:
		return writeDeleteMarker(req, current, newVersionID(), legacyNullVersion(current))
	case bucket.VersioningSuspended:
		replaced, err := nullVersion(req.Bucket, req.Key, current)
		if err != nil {
			return nil, err
		}
		if blocked := RetentionBlocks(replaced, req.BypassGovernance, time.Now().UnixMilli()); blocked != nil {
			return nil, blocked
		}
		return writeDeleteMarker(req, current, NullVersionID, nil)
	}

	if current == nil {
		return nil, ErrObjectNotFound
	}
	if blocked := RetentionBlocks(current, req.BypassGovernance, time.Now().UnixMilli()); blocked != nil {
		return nil, blocked
	}

	if _, err := storage.DeleteMetadataFromBucket(req.Bucket, req.Key); err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrObjectNotFound
		}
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

func writeDeleteMarker(req *DeleteObjectRequest, current *storage.Metadatas, versionID string, archive *storage.Metadatas) (*DeleteObjectResponse, error) {
	marker := &storage.Metadatas{
		Key:            req.Key,
		VersionID:      versionID,
		IsDeleteMarker: true,
		CreatedAt:      nowMillis(),
	}

	commit := storage.ObjectCommit{Bucket: req.Bucket, Current: marker}
	if archive != nil {
		commit.ArchiveVersions = []*storage.Metadatas{archive}
	}

	if err := storage.CommitObject(commit); err != nil {
		return nil, fmt.Errorf("failed to store delete marker: %w", err)
	}
	return &DeleteObjectResponse{VersionID: marker.VersionID, IsDeleteMarker: true}, nil
}

func deleteVersion(req *DeleteObjectRequest, current *storage.Metadatas) (*DeleteObjectResponse, error) {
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

	removal := storage.VersionRemoval{Bucket: req.Bucket, Key: req.Key, VersionID: target.VersionID}

	if current != nil && current.VersionID == target.VersionID {
		versions, err := storage.ListObjectVersions(req.Bucket, req.Key)
		if err != nil {
			return nil, fmt.Errorf("list versions of %s/%s: %w", req.Bucket, req.Key, err)
		}
		removal.Promote = newestVersion(versions, target.VersionID)
		removal.DropCurrent = removal.Promote == nil
	}

	if err := storage.RemoveObjectVersion(removal); err != nil {
		return nil, err
	}

	return &DeleteObjectResponse{VersionID: req.VersionID, IsDeleteMarker: target.IsDeleteMarker}, nil
}
