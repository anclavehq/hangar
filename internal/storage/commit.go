package storage

import (
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

type ObjectCommit struct {
	Bucket          string
	Current         *Metadatas
	ArchiveVersions []*Metadatas
	CompletedUpload *UploadRef
	Inline          *InlinePayload
	Events          []database.BatchOp
}

type UploadRef struct {
	Key      string
	UploadID string
}

var ErrInlineMismatch = errors.New("inline payload does not match the committed object")

func CommitObject(c ObjectCommit) error {
	if MetadataStoreIsLocal() {
		return commitObjectLocal(c)
	}
	return commitObjectRemote(c)
}

func (c ObjectCommit) versionRecords() []*Metadatas {
	records := append([]*Metadatas(nil), c.ArchiveVersions...)
	if c.Current.VersionID != "" {
		records = append(records, c.Current)
	}
	return records
}

func (c ObjectCommit) carriesInline(id string) bool {
	if c.Current.InlineID == id {
		return true
	}
	for _, v := range c.ArchiveVersions {
		if v.InlineID == id {
			return true
		}
	}
	return false
}

func commitObjectLocal(c ObjectCommit) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	ops := append([]database.BatchOp(nil), c.Events...)
	if c.Inline != nil {
		if !c.carriesInline(c.Inline.ID) {
			return fmt.Errorf("commit object %s/%s: %w", c.Bucket, c.Current.Key, ErrInlineMismatch)
		}
		ops = append(ops, database.BatchOp{Key: inlineKey(c.Inline.ID), Value: c.Inline.Data})
	}

	for _, v := range c.versionRecords() {
		ops = append(ops, database.BatchOp{Key: versionKey(c.Bucket, v.Key, v.VersionID), Value: encodeMetadata(v)})
	}

	if c.CompletedUpload != nil {
		uploadKeys, err := multipartRecordKeys(db, c.Bucket, c.CompletedUpload.Key, c.CompletedUpload.UploadID)
		if err != nil {
			return err
		}
		for _, k := range uploadKeys {
			ops = append(ops, database.BatchOp{Key: k, Delete: true})
		}
	}

	current := []pointerChange{{key: c.Current.Key, value: encodeMetadata(c.Current)}}
	if err := applyPointerChanges(db, c.Bucket, current, ops); err != nil {
		return fmt.Errorf("commit object %s/%s: %w", c.Bucket, c.Current.Key, err)
	}
	return nil
}

func commitObjectRemote(c ObjectCommit) error {
	if c.Inline != nil {
		return fmt.Errorf("commit object %s/%s: inline payloads need the local metadata store", c.Bucket, c.Current.Key)
	}

	var stored []*Metadatas
	for _, v := range c.versionRecords() {
		if err := StoreObjectVersion(c.Bucket, v); err != nil {
			return rollbackVersions(c.Bucket, stored, err)
		}
		stored = append(stored, v)
	}

	if err := StoreMetadataInBucket(c.Bucket, c.Current); err != nil {
		return rollbackVersions(c.Bucket, stored, err)
	}

	if c.CompletedUpload != nil {
		if _, err := DeleteMultipart(c.Bucket, c.CompletedUpload.Key, c.CompletedUpload.UploadID); err != nil {
			return fmt.Errorf("cleanup multipart %s: %w", c.CompletedUpload.UploadID, err)
		}
	}
	return appendLocalEvents(c.Events)
}

func appendLocalEvents(ops []database.BatchOp) error {
	if len(ops) == 0 {
		return nil
	}

	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}
	if err := db.ApplyBatch(ops); err != nil {
		return fmt.Errorf("append object events: %w", err)
	}
	return nil
}

func rollbackVersions(bucket string, stored []*Metadatas, cause error) error {
	if errors.Is(cause, database.ErrMetadataUnrecorded) {
		return fmt.Errorf("commit object: %w", cause)
	}
	for _, v := range stored {
		if _, err := DeleteObjectVersion(bucket, v.Key, v.VersionID); err != nil {
			return fmt.Errorf("commit object %s/%s: %w (rollback of version %s failed: %v)", bucket, v.Key, cause, v.VersionID, err)
		}
	}
	return fmt.Errorf("commit object: %w", cause)
}

type VersionRemoval struct {
	Bucket      string
	Key         string
	VersionID   string
	DropCurrent bool
	Promote     *Metadatas
	Events      []database.BatchOp
}

func RemoveObjectVersion(r VersionRemoval) error {
	if MetadataStoreIsLocal() {
		return removeObjectVersionLocal(r)
	}
	return removeObjectVersionRemote(r)
}

func removeObjectVersionLocal(r VersionRemoval) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	ops := append([]database.BatchOp(nil), r.Events...)
	if r.VersionID != "" {
		ops = append(ops, database.BatchOp{Key: versionKey(r.Bucket, r.Key, r.VersionID), Delete: true})
	}

	var current []pointerChange
	switch {
	case r.Promote != nil:
		current = append(current, pointerChange{key: r.Key, value: encodeMetadata(r.Promote)})
	case r.DropCurrent:
		current = append(current, pointerChange{key: r.Key, remove: true})
	}

	if err := applyPointerChanges(db, r.Bucket, current, ops); err != nil {
		return fmt.Errorf("remove version %s/%s@%s: %w", r.Bucket, r.Key, r.VersionID, err)
	}
	return nil
}

func removeObjectVersionRemote(r VersionRemoval) error {
	if r.VersionID != "" {
		if _, err := DeleteObjectVersion(r.Bucket, r.Key, r.VersionID); err != nil && !errors.Is(err, ErrVersionNotFound) {
			return fmt.Errorf("remove version %s/%s@%s: %w", r.Bucket, r.Key, r.VersionID, err)
		}
	}

	switch {
	case r.Promote != nil:
		if err := StoreMetadataInBucket(r.Bucket, r.Promote); err != nil {
			return fmt.Errorf("promote version %s/%s@%s: %w", r.Bucket, r.Key, r.Promote.VersionID, err)
		}
	case r.DropCurrent:
		if _, err := DeleteMetadataFromBucket(r.Bucket, r.Key); err != nil && !errors.Is(err, pebble.ErrNotFound) {
			return fmt.Errorf("drop current pointer %s/%s: %w", r.Bucket, r.Key, err)
		}
	}
	return appendLocalEvents(r.Events)
}
