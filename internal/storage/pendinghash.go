package storage

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/sowahq/hangar/internal/database"
)

var emptyObjectHashField = []byte(`"object_hash":""`)

type PendingObjectHash struct {
	Bucket string
	Key    string
	cursor []byte
}

func (p PendingObjectHash) Cursor() []byte {
	return p.cursor
}

func ListPendingObjectHashes(after []byte, limit int) ([]PendingObjectHash, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	it, err := db.NewIteratorWithPrefix([]byte(metadataPrefix))
	if err != nil {
		return nil, fmt.Errorf("iterate metadata for pending hashes: %w", err)
	}
	defer it.Close()

	valid := it.First()
	if after != nil {
		valid = it.SeekGE(after)
		if valid && bytes.Equal(it.Key(), after) {
			valid = it.Next()
		}
	}

	var pending []PendingObjectHash
	for ; valid && len(pending) < limit; valid = it.Next() {
		raw := it.Value()
		if !isBinaryRecord(raw) && !bytes.Contains(raw, emptyObjectHashField) {
			continue
		}

		entry, err := DecodeListEntry(raw)
		if err != nil || entry.IsDeleteMarker || entry.ObjectHash != "" {
			continue
		}

		bucketName, key, found := strings.Cut(string(it.Key()[len(metadataPrefix):]), "/")
		if !found {
			continue
		}
		pending = append(pending, PendingObjectHash{Bucket: bucketName, Key: key, cursor: bytes.Clone(it.Key())})
	}

	return pending, nil
}
