package storage

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"google.golang.org/protobuf/encoding/protowire"
)

const fieldOverhead = 6

func stringsSize(values ...string) int {
	size := 0
	for _, v := range values {
		size += len(v) + fieldOverhead
	}
	return size
}

func pairsSize(tags []Tag, userMetadata map[string]string) int {
	size := 0
	for _, t := range tags {
		size += len(t.Key) + len(t.Value) + 3*fieldOverhead
	}
	for k, v := range userMetadata {
		size += len(k) + len(v) + 3*fieldOverhead
	}
	return size
}

func chunkHashesSize(hashes []string) int {
	return fieldOverhead + len(hashes)*chunkDigestSize
}

func headersSize(h *ObjectHeaders) int {
	return stringsSize(h.CacheControl, h.ContentDisposition, h.ContentEncoding, h.ContentLanguage, h.Expires, h.WebsiteRedirectLocation)
}

func metadataSizeHint(m *Metadatas) int {
	size := 1 + 12*fieldOverhead + 10*len(m.PartSizes) + 10*(len(m.SSEPartNumbers)+len(m.SSEPartChunkCounts))
	size += stringsSize(m.Key, m.ETag, m.ContentType, m.ObjectHash, m.VersionID, m.InlineID, m.SSEAlgorithm,
		m.SSECustomerKeyMD5, m.SSEKeyID, m.SSEContext, m.ChecksumAlgorithm, m.ChecksumValue, m.ObjectLockMode)
	size += len(m.SSESalt) + len(m.SSENoncePrefix) + len(m.SSESealedKey) + len(m.SSEKeyCheck) + 5*fieldOverhead
	for i := range m.SSEPartNoncePrefixes {
		size += len(m.SSEPartNoncePrefixes[i]) + fieldOverhead
	}
	for i := range m.SSEPartKeySalts {
		size += len(m.SSEPartKeySalts[i]) + fieldOverhead
	}
	size += stringsSize(m.ReplicationStatus)
	for _, st := range m.ReplicationStates {
		size += len(st.Target) + len(st.Status) + 3*fieldOverhead
	}
	return size + chunkHashesSize(m.ChunkHashes) + pairsSize(m.Tags, m.UserMetadata) + headersSize(&m.ObjectHeaders)
}

func encodeMetadata(m *Metadatas) []byte {
	w := newRecordWriter(metadataSizeHint(m))

	w.string(fieldKey, m.Key)
	w.string(fieldETag, m.ETag)
	w.int64(fieldSize, m.Size)
	w.string(fieldContentType, m.ContentType)
	w.int64(fieldCreatedAt, m.CreatedAt)
	w.string(fieldObjectHash, m.ObjectHash)
	w.chunkHashes(m.ChunkHashes)
	w.string(fieldVersionID, m.VersionID)
	w.bool(fieldIsDeleteMarker, m.IsDeleteMarker)
	appendPackedVarints(w, fieldPartSizes, m.PartSizes)
	w.int64(fieldChunkSize, m.ChunkSize)
	w.string(fieldInlineID, m.InlineID)

	w.string(fieldSSEAlgorithm, m.SSEAlgorithm)
	w.string(fieldSSECustomerKeyMD5, m.SSECustomerKeyMD5)
	w.bytes(fieldSSESalt, m.SSESalt)
	w.bytes(fieldSSENoncePrefix, m.SSENoncePrefix)
	appendPackedVarints(w, fieldSSEPartNumbers, m.SSEPartNumbers)
	appendPackedVarints(w, fieldSSEPartChunkCounts, m.SSEPartChunkCounts)
	w.repeatedBytes(fieldSSEPartNoncePrefixes, m.SSEPartNoncePrefixes)
	w.repeatedBytes(fieldSSEPartKeySalts, m.SSEPartKeySalts)
	w.string(fieldSSEKeyID, m.SSEKeyID)
	w.string(fieldSSEContext, m.SSEContext)
	w.bool(fieldSSEBucketKeyEnabled, m.SSEBucketKeyEnabled)
	w.bytes(fieldSSESealedKey, m.SSESealedKey)
	w.int64(fieldSSEKeyVersion, m.SSEKeyVersion)
	w.bytes(fieldSSEKeyCheck, m.SSEKeyCheck)

	w.string(fieldChecksumAlgorithm, m.ChecksumAlgorithm)
	w.string(fieldChecksumValue, m.ChecksumValue)

	w.string(fieldObjectLockMode, m.ObjectLockMode)
	w.int64(fieldObjectLockRetain, m.ObjectLockRetainUntilMilli)
	w.bool(fieldObjectLockLegalHold, m.ObjectLockLegalHold)

	w.tags(m.Tags)
	w.string(fieldReplicationStatus, m.ReplicationStatus)
	for _, st := range m.ReplicationStates {
		w.pair(fieldReplicationTarget, st.Target, st.Status)
	}
	w.headers(&m.ObjectHeaders)

	return w.buf
}

func decodeBinaryMetadata(raw []byte, m *Metadatas) error {
	r := newRecordReader(raw)

	for r.next() {
		switch r.num {
		case fieldKey:
			m.Key = r.string()
		case fieldETag:
			m.ETag = r.string()
		case fieldSize:
			m.Size = r.int64()
		case fieldContentType:
			m.ContentType = r.string()
		case fieldCreatedAt:
			m.CreatedAt = r.int64()
		case fieldObjectHash:
			m.ObjectHash = r.string()
		case fieldChunkHashes:
			m.ChunkHashes = append(m.ChunkHashes, r.string())
		case fieldChunkDigests:
			digests := r.chunkDigests()
			m.ChunkHashes = appendHexDigests(slices.Grow(m.ChunkHashes, len(digests)/chunkDigestSize), digests)
		case fieldChunkDigestsV3:
			digests := r.chunkDigestsV3()
			m.ChunkHashes = appendV3ChunkIDs(slices.Grow(m.ChunkHashes, len(digests)/chunkChecksumLen), digests)
		case fieldVersionID:
			m.VersionID = r.string()
		case fieldIsDeleteMarker:
			m.IsDeleteMarker = r.bool()
		case fieldPartSizes:
			m.PartSizes = consumePackedVarints[int64](r)
		case fieldChunkSize:
			m.ChunkSize = r.int64()
		case fieldInlineID:
			m.InlineID = r.string()
		case fieldSSEAlgorithm:
			m.SSEAlgorithm = r.string()
		case fieldSSECustomerKeyMD5:
			m.SSECustomerKeyMD5 = r.string()
		case fieldSSESalt:
			m.SSESalt = r.bytes()
		case fieldSSENoncePrefix:
			m.SSENoncePrefix = r.bytes()
		case fieldSSEPartNumbers:
			m.SSEPartNumbers = consumePackedVarints[int](r)
		case fieldSSEPartChunkCounts:
			m.SSEPartChunkCounts = consumePackedVarints[int](r)
		case fieldSSEPartNoncePrefixes:
			m.SSEPartNoncePrefixes = append(m.SSEPartNoncePrefixes, r.bytes())
		case fieldSSEPartKeySalts:
			m.SSEPartKeySalts = append(m.SSEPartKeySalts, r.bytes())
		case fieldSSEKeyID:
			m.SSEKeyID = r.string()
		case fieldSSEContext:
			m.SSEContext = r.string()
		case fieldSSEBucketKeyEnabled:
			m.SSEBucketKeyEnabled = r.bool()
		case fieldSSESealedKey:
			m.SSESealedKey = r.bytes()
		case fieldSSEKeyVersion:
			m.SSEKeyVersion = r.int64()
		case fieldSSEKeyCheck:
			m.SSEKeyCheck = r.bytes()
		case fieldChecksumAlgorithm:
			m.ChecksumAlgorithm = r.string()
		case fieldChecksumValue:
			m.ChecksumValue = r.string()
		case fieldObjectLockMode:
			m.ObjectLockMode = r.string()
		case fieldObjectLockRetain:
			m.ObjectLockRetainUntilMilli = r.int64()
		case fieldObjectLockLegalHold:
			m.ObjectLockLegalHold = r.bool()
		case fieldTags:
			m.Tags = r.tag(m.Tags)
		case fieldReplicationStatus:
			m.ReplicationStatus = r.string()
		case fieldReplicationTarget:
			target, status := r.pair()
			m.ReplicationStates = append(m.ReplicationStates, ReplicationState{Target: target, Status: status})
		default:
			r.header(&m.ObjectHeaders)
		}
	}

	return r.err
}

func encodeMultipartHeader(h *MultipartHeader) []byte {
	w := newRecordWriter(1 + 11*fieldOverhead + len(h.SSESalt) + len(h.SSENoncePrefix) + len(h.SSESealedKey) + len(h.SSEKeyCheck) +
		stringsSize(h.Key, h.ContentType, h.UploadID, h.Bucket, h.SSEAlgorithm, h.SSECustomerKeyMD5, h.SSEKeyID, h.SSEContext, h.ChecksumAlgorithm, h.ObjectLockMode) +
		pairsSize(h.Tags, h.UserMetadata) + headersSize(&h.ObjectHeaders))

	w.string(fieldKey, h.Key)
	w.string(fieldContentType, h.ContentType)
	w.int64(fieldCreatedAt, h.CreatedAt)
	w.string(fieldUploadID, h.UploadID)
	w.string(fieldBucket, h.Bucket)

	w.string(fieldSSEAlgorithm, h.SSEAlgorithm)
	w.string(fieldSSECustomerKeyMD5, h.SSECustomerKeyMD5)
	w.bytes(fieldSSESalt, h.SSESalt)
	w.bytes(fieldSSENoncePrefix, h.SSENoncePrefix)
	w.string(fieldSSEKeyID, h.SSEKeyID)
	w.string(fieldSSEContext, h.SSEContext)
	w.bool(fieldSSEBucketKeyEnabled, h.SSEBucketKeyEnabled)
	w.bytes(fieldSSESealedKey, h.SSESealedKey)
	w.int64(fieldSSEKeyVersion, h.SSEKeyVersion)
	w.bytes(fieldSSEKeyCheck, h.SSEKeyCheck)

	w.string(fieldChecksumAlgorithm, h.ChecksumAlgorithm)

	w.string(fieldObjectLockMode, h.ObjectLockMode)
	w.int64(fieldObjectLockRetain, h.ObjectLockRetainUntilMilli)
	w.bool(fieldObjectLockLegalHold, h.ObjectLockLegalHold)

	w.tags(h.Tags)
	w.headers(&h.ObjectHeaders)

	return w.buf
}

func decodeBinaryMultipartHeader(raw []byte, h *MultipartHeader) error {
	r := newRecordReader(raw)

	for r.next() {
		switch r.num {
		case fieldKey:
			h.Key = r.string()
		case fieldContentType:
			h.ContentType = r.string()
		case fieldCreatedAt:
			h.CreatedAt = r.int64()
		case fieldUploadID:
			h.UploadID = r.string()
		case fieldBucket:
			h.Bucket = r.string()
		case fieldSSEAlgorithm:
			h.SSEAlgorithm = r.string()
		case fieldSSECustomerKeyMD5:
			h.SSECustomerKeyMD5 = r.string()
		case fieldSSESalt:
			h.SSESalt = r.bytes()
		case fieldSSENoncePrefix:
			h.SSENoncePrefix = r.bytes()
		case fieldSSEKeyID:
			h.SSEKeyID = r.string()
		case fieldSSEContext:
			h.SSEContext = r.string()
		case fieldSSEBucketKeyEnabled:
			h.SSEBucketKeyEnabled = r.bool()
		case fieldSSESealedKey:
			h.SSESealedKey = r.bytes()
		case fieldSSEKeyVersion:
			h.SSEKeyVersion = r.int64()
		case fieldSSEKeyCheck:
			h.SSEKeyCheck = r.bytes()
		case fieldChecksumAlgorithm:
			h.ChecksumAlgorithm = r.string()
		case fieldObjectLockMode:
			h.ObjectLockMode = r.string()
		case fieldObjectLockRetain:
			h.ObjectLockRetainUntilMilli = r.int64()
		case fieldObjectLockLegalHold:
			h.ObjectLockLegalHold = r.bool()
		case fieldTags:
			h.Tags = r.tag(h.Tags)
		default:
			r.header(&h.ObjectHeaders)
		}
	}

	return r.err
}

func encodeMultipartPart(p *MultipartPart) []byte {
	w := newRecordWriter(1 + 6*fieldOverhead + len(p.SSENoncePrefix) + len(p.SSEKeySalt) +
		stringsSize(p.ETag, p.ChecksumAlgorithm, p.ChecksumValue) + chunkHashesSize(p.ChunkHashes))

	w.string(fieldETag, p.ETag)
	w.int64(fieldSize, p.Size)
	w.chunkHashes(p.ChunkHashes)
	w.int64(fieldChunkSize, p.ChunkSize)
	w.int64(fieldPartNumber, int64(p.PartNumber))
	w.int64(fieldUploadedAt, p.UploadedAt)

	w.bytes(fieldSSENoncePrefix, p.SSENoncePrefix)
	w.bytes(fieldSSEKeySalt, p.SSEKeySalt)

	w.string(fieldChecksumAlgorithm, p.ChecksumAlgorithm)
	w.string(fieldChecksumValue, p.ChecksumValue)

	return w.buf
}

func decodeBinaryMultipartPart(raw []byte, p *MultipartPart) error {
	r := newRecordReader(raw)

	for r.next() {
		switch r.num {
		case fieldETag:
			p.ETag = r.string()
		case fieldSize:
			p.Size = r.int64()
		case fieldChunkHashes:
			p.ChunkHashes = append(p.ChunkHashes, r.string())
		case fieldChunkDigests:
			digests := r.chunkDigests()
			p.ChunkHashes = appendHexDigests(slices.Grow(p.ChunkHashes, len(digests)/chunkDigestSize), digests)
		case fieldChunkDigestsV3:
			digests := r.chunkDigestsV3()
			p.ChunkHashes = appendV3ChunkIDs(slices.Grow(p.ChunkHashes, len(digests)/chunkChecksumLen), digests)
		case fieldChunkSize:
			p.ChunkSize = r.int64()
		case fieldPartNumber:
			p.PartNumber = int(r.int64())
		case fieldUploadedAt:
			p.UploadedAt = r.int64()
		case fieldSSENoncePrefix:
			p.SSENoncePrefix = r.bytes()
		case fieldSSEKeySalt:
			p.SSEKeySalt = r.bytes()
		case fieldChecksumAlgorithm:
			p.ChecksumAlgorithm = r.string()
		case fieldChecksumValue:
			p.ChecksumValue = r.string()
		}
	}

	return r.err
}

func DecodeMetadata(raw []byte) (*Metadatas, error) {
	var m Metadatas
	if isBinaryRecord(raw) {
		if err := decodeBinaryMetadata(raw, &m); err != nil {
			return nil, fmt.Errorf("decode metadata: %w", err)
		}
		return &m, nil
	}

	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("failed to unmarshal metadata: %w", err)
	}
	return &m, nil
}

func decodeBucketMetadata(bucket string, raw []byte) (*Metadatas, error) {
	m, err := DecodeMetadata(raw)
	if err != nil {
		return nil, err
	}
	m.Bucket = bucket
	return m, nil
}

func decodeMultipartHeader(raw []byte) (*MultipartHeader, error) {
	var h MultipartHeader
	if isBinaryRecord(raw) {
		if err := decodeBinaryMultipartHeader(raw, &h); err != nil {
			return nil, fmt.Errorf("decode mpu header: %w", err)
		}
		return &h, nil
	}

	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("failed to unmarshal mpu header: %w", err)
	}
	return &h, nil
}

func decodeMultipartPart(raw []byte) (*MultipartPart, error) {
	var p MultipartPart
	if isBinaryRecord(raw) {
		if err := decodeBinaryMultipartPart(raw, &p); err != nil {
			return nil, fmt.Errorf("decode mpu part: %w", err)
		}
		return &p, nil
	}

	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("failed to unmarshal mpu part: %w", err)
	}
	return &p, nil
}

type ListEntry struct {
	ETag           string `json:"etag"`
	Size           int64  `json:"size"`
	ContentType    string `json:"content_type"`
	CreatedAt      int64  `json:"created_at"`
	ObjectHash     string `json:"object_hash"`
	IsDeleteMarker bool   `json:"is_delete_marker,omitempty"`
}

func DecodeListEntry(raw []byte) (ListEntry, error) {
	var e ListEntry
	if !isBinaryRecord(raw) {
		if err := json.Unmarshal(raw, &e); err != nil {
			return e, fmt.Errorf("failed to unmarshal metadata: %w", err)
		}
		return e, nil
	}

	r := newRecordReader(raw)
	for r.next() {
		switch r.num {
		case fieldETag:
			e.ETag = r.string()
		case fieldSize:
			e.Size = r.int64()
		case fieldContentType:
			e.ContentType = r.string()
		case fieldCreatedAt:
			e.CreatedAt = r.int64()
		case fieldObjectHash:
			e.ObjectHash = r.string()
		case fieldIsDeleteMarker:
			e.IsDeleteMarker = r.bool()
		}
	}
	if r.err != nil {
		return e, fmt.Errorf("decode list entry: %w", r.err)
	}
	return e, nil
}

func (m *Metadatas) ListEntry() ListEntry {
	return ListEntry{
		ETag:           m.ETag,
		Size:           m.Size,
		ContentType:    m.ContentType,
		CreatedAt:      m.CreatedAt,
		ObjectHash:     m.ObjectHash,
		IsDeleteMarker: m.IsDeleteMarker,
	}
}

type chunkRef struct {
	digest []byte
	v3     bool
	name   string
}

func (c chunkRef) String() string {
	switch {
	case c.v3:
		return hex.EncodeToString(c.digest) + chunkIDSuffixV3
	case c.digest != nil:
		return hex.EncodeToString(c.digest)
	}
	return c.name
}

func (c chunkRef) bloomKey() bloomHash {
	switch {
	case c.v3:
		return shortDigestBloomHash(c.digest)
	case c.digest != nil:
		return legacyDigestBloomHash(c.digest)
	}
	return bloomKey(c.name)
}

func visitChunkRefs(raw []byte, fn func(chunkRef)) error {
	return visitRecordRefs(raw, fn, nil)
}

func visitRecordRefs(raw []byte, chunkFn func(chunkRef), inlineFn func(id string)) error {
	if !isBinaryRecord(raw) {
		var rec chunkRefRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		for _, h := range rec.ChunkHashes {
			chunkFn(chunkRef{name: h})
		}
		if inlineFn != nil && rec.InlineID != "" {
			inlineFn(rec.InlineID)
		}
		return nil
	}

	r := newRecordReader(raw)
	for r.next() {
		switch r.num {
		case fieldChunkHashes:
			if !r.expect(protowire.BytesType) {
				return r.err
			}
			chunkFn(chunkRef{name: string(r.value)})
		case fieldChunkDigests:
			digests := r.chunkDigests()
			for off := 0; off < len(digests); off += chunkDigestSize {
				chunkFn(chunkRef{digest: digests[off : off+chunkDigestSize]})
			}
		case fieldChunkDigestsV3:
			digests := r.chunkDigestsV3()
			for off := 0; off < len(digests); off += chunkChecksumLen {
				chunkFn(chunkRef{digest: digests[off : off+chunkChecksumLen], v3: true})
			}
		case fieldInlineID:
			if inlineFn == nil {
				continue
			}
			if id := r.string(); id != "" {
				inlineFn(id)
			}
		}
	}
	return r.err
}
