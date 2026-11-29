package storage

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	binaryRecordV1 byte = 0x01
	binaryRecordV2 byte = 0x02
)

const chunkDigestSize = 32

const userMetadataStackKeys = 16

const (
	fieldKey                  protowire.Number = 1
	fieldETag                 protowire.Number = 2
	fieldSize                 protowire.Number = 3
	fieldContentType          protowire.Number = 4
	fieldCreatedAt            protowire.Number = 5
	fieldObjectHash           protowire.Number = 6
	fieldChunkHashes          protowire.Number = 7
	fieldChunkDigests         protowire.Number = 8
	fieldVersionID            protowire.Number = 9
	fieldIsDeleteMarker       protowire.Number = 10
	fieldPartSizes            protowire.Number = 11
	fieldChunkSize            protowire.Number = 12
	fieldInlineID             protowire.Number = 13
	fieldUploadID             protowire.Number = 14
	fieldBucket               protowire.Number = 15
	fieldPartNumber           protowire.Number = 16
	fieldUploadedAt           protowire.Number = 17
	fieldChunkDigestsV3       protowire.Number = 18
	fieldSSEAlgorithm         protowire.Number = 20
	fieldSSECustomerKeyMD5    protowire.Number = 21
	fieldSSESalt              protowire.Number = 22
	fieldSSENoncePrefix       protowire.Number = 23
	fieldSSEPartNumbers       protowire.Number = 24
	fieldSSEPartChunkCounts   protowire.Number = 25
	fieldSSEPartNoncePrefixes protowire.Number = 26
	fieldSSEPartKeySalts      protowire.Number = 27
	fieldSSEKeyID             protowire.Number = 28
	fieldSSEKeySalt           protowire.Number = 29
	fieldChecksumAlgorithm    protowire.Number = 30
	fieldChecksumValue        protowire.Number = 31
	fieldSSEContext           protowire.Number = 32
	fieldSSEBucketKeyEnabled  protowire.Number = 33
	fieldSSESealedKey         protowire.Number = 34
	fieldSSEKeyVersion        protowire.Number = 35
	fieldSSEKeyCheck          protowire.Number = 36
	fieldObjectLockMode       protowire.Number = 40
	fieldObjectLockRetain     protowire.Number = 41
	fieldObjectLockLegalHold  protowire.Number = 42
	fieldTags                 protowire.Number = 50
	fieldCacheControl         protowire.Number = 60
	fieldContentDisposition   protowire.Number = 61
	fieldContentEncoding      protowire.Number = 62
	fieldContentLanguage      protowire.Number = 63
	fieldExpires              protowire.Number = 64
	fieldUserMetadata         protowire.Number = 65
	fieldWebsiteRedirect      protowire.Number = 66
	fieldReplicationStatus    protowire.Number = 70
	fieldReplicationTarget    protowire.Number = 71
)

const (
	fieldPairKey   protowire.Number = 1
	fieldPairValue protowire.Number = 2

	fieldReplicationAttempts protowire.Number = 3
	fieldReplicationRetryAt  protowire.Number = 4
)

var errMalformedRecord = errors.New("malformed binary record")

func isBinaryRecord(raw []byte) bool {
	return len(raw) > 0 && (raw[0] == binaryRecordV1 || raw[0] == binaryRecordV2)
}

type recordWriter struct {
	buf []byte
}

func newRecordWriter(sizeHint int) *recordWriter {
	buf := make([]byte, 1, sizeHint)
	buf[0] = binaryRecordV1
	return &recordWriter{buf: buf}
}

func (w *recordWriter) string(num protowire.Number, v string) {
	if v == "" {
		return
	}

	w.buf = protowire.AppendTag(w.buf, num, protowire.BytesType)
	w.buf = protowire.AppendString(w.buf, v)
}

func (w *recordWriter) bytes(num protowire.Number, v []byte) {
	if len(v) == 0 {
		return
	}

	w.buf = protowire.AppendTag(w.buf, num, protowire.BytesType)
	w.buf = protowire.AppendBytes(w.buf, v)
}

func (w *recordWriter) repeatedBytes(num protowire.Number, values [][]byte) {
	for _, v := range values {
		w.buf = protowire.AppendTag(w.buf, num, protowire.BytesType)
		w.buf = protowire.AppendBytes(w.buf, v)
	}
}

func (w *recordWriter) int64(num protowire.Number, v int64) {
	if v == 0 {
		return
	}

	w.buf = protowire.AppendTag(w.buf, num, protowire.VarintType)
	w.buf = protowire.AppendVarint(w.buf, protowire.EncodeZigZag(v))
}

func (w *recordWriter) bool(num protowire.Number, v bool) {
	if !v {
		return
	}

	w.buf = protowire.AppendTag(w.buf, num, protowire.VarintType)
	w.buf = protowire.AppendVarint(w.buf, 1)
}

func appendPackedVarints[T int | int64](w *recordWriter, num protowire.Number, values []T) {
	if len(values) == 0 {
		return
	}

	size := 0
	for _, v := range values {
		size += protowire.SizeVarint(protowire.EncodeZigZag(int64(v)))
	}

	w.buf = protowire.AppendTag(w.buf, num, protowire.BytesType)
	w.buf = protowire.AppendVarint(w.buf, uint64(size))
	for _, v := range values {
		w.buf = protowire.AppendVarint(w.buf, protowire.EncodeZigZag(int64(v)))
	}
}

func (w *recordWriter) pair(num protowire.Number, key, value string) {
	size := protowire.SizeTag(fieldPairKey) + protowire.SizeBytes(len(key)) +
		protowire.SizeTag(fieldPairValue) + protowire.SizeBytes(len(value))

	w.buf = protowire.AppendTag(w.buf, num, protowire.BytesType)
	w.buf = protowire.AppendVarint(w.buf, uint64(size))
	w.buf = protowire.AppendTag(w.buf, fieldPairKey, protowire.BytesType)
	w.buf = protowire.AppendString(w.buf, key)
	w.buf = protowire.AppendTag(w.buf, fieldPairValue, protowire.BytesType)
	w.buf = protowire.AppendString(w.buf, value)
}

// replicationState extends the key/value pair of a target with its retry fields, which readers
// that predate them skip.
func (w *recordWriter) replicationState(st ReplicationState) {
	size := protowire.SizeTag(fieldPairKey) + protowire.SizeBytes(len(st.Target)) +
		protowire.SizeTag(fieldPairValue) + protowire.SizeBytes(len(st.Status))
	if st.Attempts != 0 {
		size += protowire.SizeTag(fieldReplicationAttempts) + protowire.SizeVarint(protowire.EncodeZigZag(st.Attempts))
	}
	if st.RetryAt != 0 {
		size += protowire.SizeTag(fieldReplicationRetryAt) + protowire.SizeVarint(protowire.EncodeZigZag(st.RetryAt))
	}

	w.buf = protowire.AppendTag(w.buf, fieldReplicationTarget, protowire.BytesType)
	w.buf = protowire.AppendVarint(w.buf, uint64(size))
	w.buf = protowire.AppendTag(w.buf, fieldPairKey, protowire.BytesType)
	w.buf = protowire.AppendString(w.buf, st.Target)
	w.buf = protowire.AppendTag(w.buf, fieldPairValue, protowire.BytesType)
	w.buf = protowire.AppendString(w.buf, st.Status)
	w.int64(fieldReplicationAttempts, st.Attempts)
	w.int64(fieldReplicationRetryAt, st.RetryAt)
}

func (w *recordWriter) tags(tags []Tag) {
	for _, t := range tags {
		w.pair(fieldTags, t.Key, t.Value)
	}
}

type chunkIDKind uint8

const (
	chunkIDNamed chunkIDKind = iota
	chunkIDLegacyDigest
	chunkIDV3Digest
)

func classifyChunkID(id string) chunkIDKind {
	var legacy [chunkDigestSize]byte
	if decodeLowerHex(legacy[:], id) {
		return chunkIDLegacyDigest
	}

	base, isV3 := strings.CutSuffix(id, chunkIDSuffixV3)
	var short [chunkChecksumLen]byte
	if isV3 && decodeLowerHex(short[:], base) {
		return chunkIDV3Digest
	}
	return chunkIDNamed
}

func (w *recordWriter) chunkHashes(hashes []string) {
	for start := 0; start < len(hashes); {
		kind := classifyChunkID(hashes[start])
		end := start + 1
		for end < len(hashes) && classifyChunkID(hashes[end]) == kind {
			end++
		}

		w.chunkRun(kind, hashes[start:end])
		start = end
	}
}

func (w *recordWriter) chunkRun(kind chunkIDKind, hashes []string) {
	switch kind {
	case chunkIDLegacyDigest:
		w.packedDigests(fieldChunkDigests, chunkDigestSize, hashes, func(h string) string { return h })
	case chunkIDV3Digest:
		w.buf[0] = binaryRecordV2
		w.packedDigests(fieldChunkDigestsV3, chunkChecksumLen, hashes, func(h string) string {
			return h[:len(h)-len(chunkIDSuffixV3)]
		})
	default:
		for _, h := range hashes {
			w.buf = protowire.AppendTag(w.buf, fieldChunkHashes, protowire.BytesType)
			w.buf = protowire.AppendString(w.buf, h)
		}
	}
}

func (w *recordWriter) packedDigests(num protowire.Number, size int, hashes []string, hexOf func(string) string) {
	w.buf = protowire.AppendTag(w.buf, num, protowire.BytesType)
	w.buf = protowire.AppendVarint(w.buf, uint64(len(hashes)*size))

	for _, h := range hashes {
		start := len(w.buf)
		w.buf = append(w.buf, make([]byte, size)...)
		decodeLowerHex(w.buf[start:], hexOf(h))
	}
}

var lowerHexValues = buildLowerHexValues()

func buildLowerHexValues() [256]byte {
	var t [256]byte
	for i := range t {
		t[i] = 0xff
	}
	for c := byte('0'); c <= '9'; c++ {
		t[c] = c - '0'
	}
	for c := byte('a'); c <= 'f'; c++ {
		t[c] = c - 'a' + 10
	}
	return t
}

func (w *recordWriter) headers(h *ObjectHeaders) {
	w.string(fieldCacheControl, h.CacheControl)
	w.string(fieldContentDisposition, h.ContentDisposition)
	w.string(fieldContentEncoding, h.ContentEncoding)
	w.string(fieldContentLanguage, h.ContentLanguage)
	w.string(fieldExpires, h.Expires)
	w.string(fieldWebsiteRedirect, h.WebsiteRedirectLocation)

	if len(h.UserMetadata) == 0 {
		return
	}

	keys := make([]string, 0, userMetadataStackKeys)
	for k := range h.UserMetadata {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, k := range keys {
		w.pair(fieldUserMetadata, k, h.UserMetadata[k])
	}
}

type recordReader struct {
	buf    []byte
	num    protowire.Number
	typ    protowire.Type
	varint uint64
	value  []byte
	err    error
}

func newRecordReader(raw []byte) *recordReader {
	return &recordReader{buf: raw[1:]}
}

func (r *recordReader) next() bool {
	if len(r.buf) == 0 || r.err != nil {
		return false
	}

	num, typ, n := protowire.ConsumeTag(r.buf)
	if n < 0 {
		r.err = fmt.Errorf("%w: tag: %v", errMalformedRecord, protowire.ParseError(n))
		return false
	}
	r.buf = r.buf[n:]
	r.num, r.typ = num, typ

	switch typ {
	case protowire.VarintType:
		r.varint, n = protowire.ConsumeVarint(r.buf)
	case protowire.BytesType:
		r.value, n = protowire.ConsumeBytes(r.buf)
	default:
		n = protowire.ConsumeFieldValue(num, typ, r.buf)
	}
	if n < 0 {
		r.err = fmt.Errorf("%w: field %d: %v", errMalformedRecord, num, protowire.ParseError(n))
		return false
	}
	r.buf = r.buf[n:]
	return true
}

func (r *recordReader) expect(typ protowire.Type) bool {
	if r.typ == typ {
		return true
	}

	r.err = fmt.Errorf("%w: field %d has wire type %d, want %d", errMalformedRecord, r.num, r.typ, typ)
	return false
}

func (r *recordReader) string() string {
	if !r.expect(protowire.BytesType) {
		return ""
	}
	return string(r.value)
}

func (r *recordReader) bytes() []byte {
	if !r.expect(protowire.BytesType) {
		return nil
	}
	return append([]byte{}, r.value...)
}

func (r *recordReader) int64() int64 {
	if !r.expect(protowire.VarintType) {
		return 0
	}
	return protowire.DecodeZigZag(r.varint)
}

func (r *recordReader) bool() bool {
	if !r.expect(protowire.VarintType) {
		return false
	}
	return r.varint != 0
}

func consumePackedVarints[T int | int64](r *recordReader) []T {
	if !r.expect(protowire.BytesType) {
		return nil
	}

	var out []T
	for b := r.value; len(b) > 0; {
		v, n := protowire.ConsumeVarint(b)
		if n < 0 {
			r.err = fmt.Errorf("%w: packed field %d: %v", errMalformedRecord, r.num, protowire.ParseError(n))
			return nil
		}
		out = append(out, T(protowire.DecodeZigZag(v)))
		b = b[n:]
	}
	return out
}

func (r *recordReader) pair() (string, string) {
	if !r.expect(protowire.BytesType) {
		return "", ""
	}

	inner := &recordReader{buf: r.value}
	var key, value string
	for inner.next() {
		switch inner.num {
		case fieldPairKey:
			key = inner.string()
		case fieldPairValue:
			value = inner.string()
		}
	}
	if inner.err != nil {
		r.err = inner.err
	}
	return key, value
}

func (r *recordReader) replicationState() ReplicationState {
	if !r.expect(protowire.BytesType) {
		return ReplicationState{}
	}

	inner := &recordReader{buf: r.value}
	var st ReplicationState
	for inner.next() {
		switch inner.num {
		case fieldPairKey:
			st.Target = inner.string()
		case fieldPairValue:
			st.Status = inner.string()
		case fieldReplicationAttempts:
			st.Attempts = inner.int64()
		case fieldReplicationRetryAt:
			st.RetryAt = inner.int64()
		}
	}
	if inner.err != nil {
		r.err = inner.err
	}
	return st
}

func (r *recordReader) chunkDigests() []byte {
	if !r.expect(protowire.BytesType) {
		return nil
	}

	if len(r.value)%chunkDigestSize != 0 {
		r.err = fmt.Errorf("%w: chunk digests length %d", errMalformedRecord, len(r.value))
		return nil
	}
	return r.value
}

func (r *recordReader) chunkDigestsV3() []byte {
	if !r.expect(protowire.BytesType) {
		return nil
	}

	if len(r.value)%chunkChecksumLen != 0 {
		r.err = fmt.Errorf("%w: v3 chunk digests length %d", errMalformedRecord, len(r.value))
		return nil
	}
	return r.value
}

func appendV3ChunkIDs(dst []string, digests []byte) []string {
	hexWidth := hex.EncodedLen(chunkChecksumLen)
	width := hexWidth + len(chunkIDSuffixV3)
	count := len(digests) / chunkChecksumLen

	buf := make([]byte, count*width)
	for i := 0; i < count; i++ {
		out := buf[i*width:]
		hex.Encode(out, digests[i*chunkChecksumLen:(i+1)*chunkChecksumLen])
		copy(out[hexWidth:], chunkIDSuffixV3)
	}

	encoded := string(buf)
	for off := 0; off < len(encoded); off += width {
		dst = append(dst, encoded[off:off+width])
	}
	return dst
}

func appendHexDigests(dst []string, digests []byte) []string {
	encoded := hex.EncodeToString(digests)
	width := hex.EncodedLen(chunkDigestSize)

	for off := 0; off < len(encoded); off += width {
		dst = append(dst, encoded[off:off+width])
	}
	return dst
}

func (r *recordReader) header(h *ObjectHeaders) {
	switch r.num {
	case fieldCacheControl:
		h.CacheControl = r.string()
	case fieldContentDisposition:
		h.ContentDisposition = r.string()
	case fieldContentEncoding:
		h.ContentEncoding = r.string()
	case fieldContentLanguage:
		h.ContentLanguage = r.string()
	case fieldExpires:
		h.Expires = r.string()
	case fieldWebsiteRedirect:
		h.WebsiteRedirectLocation = r.string()
	case fieldUserMetadata:
		k, v := r.pair()
		if h.UserMetadata == nil {
			h.UserMetadata = make(map[string]string)
		}
		h.UserMetadata[k] = v
	}
}

func (r *recordReader) tag(tags []Tag) []Tag {
	k, v := r.pair()
	return append(tags, Tag{Key: k, Value: v})
}
