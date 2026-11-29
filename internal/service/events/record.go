package events

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
)

type Name string

const (
	ObjectCreatedPut                     Name = "s3:ObjectCreated:Put"
	ObjectCreatedPost                    Name = "s3:ObjectCreated:Post"
	ObjectCreatedCopy                    Name = "s3:ObjectCreated:Copy"
	ObjectCreatedCompleteMultipartUpload Name = "s3:ObjectCreated:CompleteMultipartUpload"
	ObjectRemovedDelete                  Name = "s3:ObjectRemoved:Delete"
	ObjectRemovedDeleteMarkerCreated     Name = "s3:ObjectRemoved:DeleteMarkerCreated"
	LifecycleExpirationDelete            Name = "s3:LifecycleExpiration:Delete"
	LifecycleExpirationDeleteMarker      Name = "s3:LifecycleExpiration:DeleteMarkerCreated"
)

var KnownNames = []Name{
	ObjectCreatedPut,
	ObjectCreatedPost,
	ObjectCreatedCopy,
	ObjectCreatedCompleteMultipartUpload,
	ObjectRemovedDelete,
	ObjectRemovedDeleteMarkerCreated,
	LifecycleExpirationDelete,
	LifecycleExpirationDeleteMarker,
}

func (n Name) IsCreation() bool {
	return strings.HasPrefix(string(n), "s3:ObjectCreated:")
}

type Origin struct {
	RequestID string
	Principal string
	SourceIP  string
}

type OriginSource interface {
	ResolveOrigin() Origin
}

type Record struct {
	Sequence  uint64 `json:"seq"`
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	VersionID string `json:"version_id,omitempty"`
	Name      Name   `json:"name"`
	Size      int64  `json:"size,omitempty"`
	ETag      string `json:"etag,omitempty"`
	TimeMilli int64  `json:"time"`
	RequestID string `json:"request_id,omitempty"`
	Principal string `json:"principal,omitempty"`
	SourceIP  string `json:"source_ip,omitempty"`
}

func (r *Record) SetOrigin(src OriginSource) {
	if src == nil {
		return
	}

	o := src.ResolveOrigin()
	r.RequestID = o.RequestID
	r.Principal = o.Principal
	r.SourceIP = o.SourceIP
}

const (
	keyPrefix       = "evq:"
	recordKeyPrefix = keyPrefix + "r:"
	cursorKeyPrefix = keyPrefix + "c:"
	highWaterKey    = keyPrefix + "hwm"
	sequenceLen     = 8
)

func recordKey(seq uint64) []byte {
	key := make([]byte, len(recordKeyPrefix)+sequenceLen)
	copy(key, recordKeyPrefix)
	binary.BigEndian.PutUint64(key[len(recordKeyPrefix):], seq)
	return key
}

func sequenceFromRecordKey(key []byte) (uint64, error) {
	if len(key) != len(recordKeyPrefix)+sequenceLen {
		return 0, fmt.Errorf("outbox record key %q has an unexpected length", key)
	}
	return binary.BigEndian.Uint64(key[len(recordKeyPrefix):]), nil
}

func cursorKey(consumer string) []byte {
	return []byte(cursorKeyPrefix + consumer)
}

func encodeSequence(seq uint64) []byte {
	buf := make([]byte, sequenceLen)
	binary.BigEndian.PutUint64(buf, seq)
	return buf
}

func decodeSequence(raw []byte) (uint64, error) {
	if len(raw) != sequenceLen {
		return 0, fmt.Errorf("outbox sequence has %d bytes, want %d", len(raw), sequenceLen)
	}
	return binary.BigEndian.Uint64(raw), nil
}

func decodeRecord(raw []byte) (Record, error) {
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Record{}, fmt.Errorf("decode outbox record: %w", err)
	}
	return rec, nil
}
