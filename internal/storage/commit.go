package storage

import (
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/sowahq/hangar/internal/database"
)

type ObjectCommit struct {
	Bucket          string
	Current         *Metadatas
	ArchiveVersions []*Metadatas
	CompletedUpload string
	Inline          *InlinePayload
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

func commitObjectLocal(c ObjectCommit) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	var ops []database.BatchOp
	if c.Inline != nil {
		if c.Inline.ID != c.Current.InlineID {
			return fmt.Errorf("commit object %s/%s: %w", c.Bucket, c.Current.Key, ErrInlineMismatch)
		}
		ops = append(ops, database.BatchOp{Key: inlineKey(c.Inline.ID), Value: c.Inline.Data})
	}

	for _, v := range c.versionRecords() {
		ops = append(ops, database.BatchOp{Key: versionKey(c.Bucket, v.Key, v.VersionID), Value: encodeMetadata(v)})
	}

	ops = append(ops, database.BatchOp{Key: LocalMetadataStore{}.key(c.Bucket, c.Current.Key), Value: encodeMetadata(c.Current)})

	if c.CompletedUpload != "" {
		uploadKeys, err := multipartRecordKeys(db, c.Bucket, c.Current.Key, c.CompletedUpload)
		if err != nil {
			return err
		}
		for _, k := range uploadKeys {
			ops = append(ops, database.BatchOp{Key: k, Delete: true})
		}
	}

	if err := db.ApplyBatch(ops); err != nil {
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

	if c.CompletedUpload != "" {
		if _, err := DeleteMultipart(c.Bucket, c.Current.Key, c.CompletedUpload); err != nil {
			return fmt.Errorf("cleanup multipart %s: %w", c.CompletedUpload, err)
		}
	}
	return nil
}

func rollbackVersions(bucket string, stored []*Metadatas, cause error) error {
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

	var ops []database.BatchOp
	if r.VersionID != "" {
		ops = append(ops, database.BatchOp{Key: versionKey(r.Bucket, r.Key, r.VersionID), Delete: true})
	}

	pointer := LocalMetadataStore{}.key(r.Bucket, r.Key)
	switch {
	case r.Promote != nil:
		ops = append(ops, database.BatchOp{Key: pointer, Value: encodeMetadata(r.Promote)})
	case r.DropCurrent:
		ops = append(ops, database.BatchOp{Key: pointer, Delete: true})
	}

	if err := db.ApplyBatch(ops); err != nil {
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
	return nil
}
