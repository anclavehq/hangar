package storage

import (
	"bytes"
	"fmt"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/anclavehq/hangar/internal/database"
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
		if !needsObjectHash(it.Value()) {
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

func needsObjectHash(raw []byte) bool {
	if !isBinaryRecord(raw) {
		if !bytes.Contains(raw, emptyObjectHashField) {
			return false
		}
		entry, err := DecodeListEntry(raw)
		return err == nil && !entry.IsDeleteMarker && entry.ObjectHash == ""
	}

	r := recordReader{buf: raw[1:]}
	for r.next() {
		switch r.num {
		case fieldObjectHash:
			if r.typ != protowire.BytesType || len(r.value) > 0 {
				return false
			}
		case fieldIsDeleteMarker:
			if r.typ != protowire.VarintType || r.varint != 0 {
				return false
			}
		}
	}
	return r.err == nil
}
