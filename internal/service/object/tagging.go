package object

import (
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

func loadObjectForTagging(bucketName, key, versionID string) (*storage.Metadatas, error) {
	if versionID != "" {
		m, err := GetVersionMetadata(bucketName, key, versionID)
		if Unavailable(err) {
			return nil, err
		}
		if err != nil {
			return nil, ErrObjectNotFound
		}
		return m, nil
	}
	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if Unavailable(err) {
		return nil, err
	}
	if err != nil || m == nil {
		return nil, ErrObjectNotFound
	}
	if m.IsDeleteMarker {
		return nil, ErrObjectNotFound
	}
	return m, nil
}

func setObjectTags(bucketName, key, versionID string, tags []storage.Tag) error {
	_, err := mutateMetadata(bucketName, key, versionID, func(m *storage.Metadatas) error {
		if versionID == "" && m.IsDeleteMarker {
			return ErrObjectNotFound
		}
		m.Tags = tags
		return nil
	})
	if errors.Is(err, storage.ErrMetadataNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return ErrObjectNotFound
	}
	if err != nil {
		return fmt.Errorf("save tags for %s/%s: %w", bucketName, key, err)
	}
	return nil
}

func PutObjectTagging(bucketName, key, versionID string, tags []storage.Tag) error {
	if err := bucket.ValidateTags(tags); err != nil {
		return err
	}
	return setObjectTags(bucketName, key, versionID, tags)
}

func GetObjectTagging(bucketName, key, versionID string) ([]storage.Tag, error) {
	m, err := loadObjectForTagging(bucketName, key, versionID)
	if err != nil {
		return nil, err
	}
	return m.Tags, nil
}

func DeleteObjectTagging(bucketName, key, versionID string) error {
	return setObjectTags(bucketName, key, versionID, nil)
}
