package storage

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/testutil"
)

func fullMetadata() *Metadatas {
	m := benchMetadata()
	m.IsDeleteMarker = true
	m.InlineID = "inline-01"
	m.SSEAlgorithm = "AES256"
	m.SSECustomerKeyMD5 = "md5=="
	m.SSESalt = []byte{1, 2, 3}
	m.SSENoncePrefix = []byte{4, 5}
	m.SSEPartNumbers = []int{1, 2, 3}
	m.SSEPartChunkCounts = []int{4, 4, 2}
	m.SSEPartNoncePrefixes = [][]byte{{9}, {8, 7}, {6}}
	m.SSEPartKeySalts = [][]byte{{1}, {2}, {3}}
	m.SSEKeyID = "key-1"
	m.ObjectLockMode = "GOVERNANCE"
	m.ObjectLockRetainUntilMilli = 1893456000000
	m.ObjectLockLegalHold = true
	m.ContentDisposition = "attachment"
	m.ContentEncoding = "gzip"
	m.ContentLanguage = "fr"
	m.Expires = "Wed, 21 Oct 2026 07:28:00 GMT"
	return m
}

func fullMultipartHeader() *MultipartHeader {
	return &MultipartHeader{
		UploadID:                   "upload-1",
		Bucket:                     "b",
		Key:                        "dir/key",
		CreatedAt:                  1764240000000,
		ContentType:                "text/plain",
		SSEAlgorithm:               "aws:kms",
		SSECustomerKeyMD5:          "md5",
		SSESalt:                    []byte{1},
		SSENoncePrefix:             []byte{2},
		SSEKeyID:                   "kid",
		ChecksumAlgorithm:          "CRC64NVME",
		ObjectLockMode:             "COMPLIANCE",
		ObjectLockRetainUntilMilli: 1,
		ObjectLockLegalHold:        true,
		Tags:                       []Tag{{Key: "a", Value: "1"}},
		ObjectHeaders:              ObjectHeaders{CacheControl: "no-cache", UserMetadata: map[string]string{"x": "y"}},
	}
}

func fullMultipartPart() *MultipartPart {
	return &MultipartPart{
		PartNumber:        7,
		Size:              5 << 20,
		ETag:              "\"etag\"",
		ChunkHashes:       []string{liveTestHash("p1"), liveTestHash("p2")},
		UploadedAt:        1764240000001,
		ChunkSize:         4 << 20,
		SSENoncePrefix:    []byte{3},
		SSEKeySalt:        []byte{4},
		ChecksumAlgorithm: "CRC32",
		ChecksumValue:     "AAAAAA==",
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()

	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}

func TestMetadataRecordRoundTrip(t *testing.T) {
	mixedHashes := benchMetadata()
	mixedHashes.ChunkHashes = []string{liveTestHash("a"), "not-hex", liveTestHash("b")}

	upperHex := benchMetadata()
	upperHex.ChunkHashes = []string{"ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"}

	negative := &Metadatas{Key: "k", Size: -1, CreatedAt: -5}

	tests := []struct {
		name string
		meta *Metadatas
	}{
		{"every field set", fullMetadata()},
		{"realistic object", benchMetadata()},
		{"mixed chunk hash formats", mixedHashes},
		{"uppercase hex hashes", upperHex},
		{"negative integers", negative},
		{"empty record", &Metadatas{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			formats := map[string][]byte{
				"binary": encodeMetadata(tt.meta),
				"json":   mustJSON(t, tt.meta),
			}
			for format, raw := range formats {
				got, err := DecodeMetadata(raw)
				if err != nil {
					t.Fatalf("%s DecodeMetadata: %v", format, err)
				}
				if !reflect.DeepEqual(got, tt.meta) {
					t.Errorf("%s round trip:\n got=%+v\nwant=%+v", format, got, tt.meta)
				}
			}
		})
	}
}

func TestMultipartRecordsRoundTrip(t *testing.T) {
	header := fullMultipartHeader()
	part := fullMultipartPart()

	tests := []struct {
		name   string
		raw    []byte
		decode func([]byte) (any, error)
		want   any
	}{
		{"binary header", encodeMultipartHeader(header), func(b []byte) (any, error) { return decodeMultipartHeader(b) }, header},
		{"json header", mustJSON(t, header), func(b []byte) (any, error) { return decodeMultipartHeader(b) }, header},
		{"binary part", encodeMultipartPart(part), func(b []byte) (any, error) { return decodeMultipartPart(b) }, part},
		{"json part", mustJSON(t, part), func(b []byte) (any, error) { return decodeMultipartPart(b) }, part},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.decode(tt.raw)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("round trip:\n got=%+v\nwant=%+v", got, tt.want)
			}
		})
	}
}

func TestLegacyJSONFixturesDecode(t *testing.T) {
	const legacyMetadata = `{"key":"docs/a.txt","etag":"\"abc\"","size":12,"content_type":"text/plain","created_at":1700000000000,"object_hash":"h","chunk_hashes":["c1"],"inline_id":"i1","tags":[{"key":"t","value":"v"}],"user_metadata":{"owner":"me"}}`
	const legacyPart = `{"part_number":2,"size":5,"etag":"\"e\"","chunk_hashes":["c2"],"uploaded_at":1700000000001}`
	const legacyHeader = `{"upload_id":"u","bucket":"b","key":"k","created_at":1700000000002,"content_type":"x/y"}`

	m, err := DecodeMetadata([]byte(legacyMetadata))
	if err != nil {
		t.Fatalf("DecodeMetadata: %v", err)
	}
	wantMeta := &Metadatas{
		Key: "docs/a.txt", ETag: "\"abc\"", Size: 12, ContentType: "text/plain", CreatedAt: 1700000000000,
		ObjectHash: "h", ChunkHashes: []string{"c1"}, InlineID: "i1", Tags: []Tag{{Key: "t", Value: "v"}},
		ObjectHeaders: ObjectHeaders{UserMetadata: map[string]string{"owner": "me"}},
	}
	if !reflect.DeepEqual(m, wantMeta) {
		t.Errorf("metadata:\n got=%+v\nwant=%+v", m, wantMeta)
	}

	p, err := decodeMultipartPart([]byte(legacyPart))
	if err != nil {
		t.Fatalf("decodeMultipartPart: %v", err)
	}
	if p.PartNumber != 2 || p.UploadedAt != 1700000000001 || p.ChunkHashes[0] != "c2" {
		t.Errorf("part: got=%+v", p)
	}

	h, err := decodeMultipartHeader([]byte(legacyHeader))
	if err != nil {
		t.Fatalf("decodeMultipartHeader: %v", err)
	}
	if h.UploadID != "u" || h.Key != "k" || h.CreatedAt != 1700000000002 {
		t.Errorf("header: got=%+v", h)
	}

	entry, err := DecodeListEntry([]byte(legacyMetadata))
	if err != nil {
		t.Fatalf("DecodeListEntry: %v", err)
	}
	if entry != m.ListEntry() {
		t.Errorf("list entry: got=%+v want=%+v", entry, m.ListEntry())
	}

	id, err := decodeInlineRef([]byte(legacyMetadata))
	if err != nil || id != "i1" {
		t.Errorf("inline ref: got=%q err=%v", id, err)
	}
}

func TestPartialDecodersMatchFullDecode(t *testing.T) {
	mixed := fullMetadata()
	mixed.ChunkHashes = []string{liveTestHash("a"), "not-hex"}

	for _, m := range []*Metadatas{fullMetadata(), mixed} {
		for format, raw := range map[string][]byte{"binary": encodeMetadata(m), "json": mustJSON(t, m)} {
			entry, err := DecodeListEntry(raw)
			if err != nil {
				t.Fatalf("%s DecodeListEntry: %v", format, err)
			}
			if entry != m.ListEntry() {
				t.Errorf("%s list entry: got=%+v want=%+v", format, entry, m.ListEntry())
			}

			var refs []string
			if err := visitChunkRefs(raw, func(r chunkRef) { refs = append(refs, r.String()) }); err != nil {
				t.Fatalf("%s visitChunkRefs: %v", format, err)
			}
			if !reflect.DeepEqual(refs, m.ChunkHashes) {
				t.Errorf("%s chunk refs: got=%v want=%v", format, refs, m.ChunkHashes)
			}

			id, err := decodeInlineRef(raw)
			if err != nil || id != m.InlineID {
				t.Errorf("%s inline ref: got=%q err=%v", format, id, err)
			}
		}
	}
}

func TestMalformedBinaryRecordsFail(t *testing.T) {
	valid := encodeMetadata(fullMetadata())

	tests := []struct {
		name string
		raw  []byte
	}{
		{"truncated", valid[:len(valid)/2]},
		{"bad digest length", []byte{binaryRecordV1, byte(fieldChunkDigests<<3 | 2), 3, 1, 2, 3}},
		{"wrong wire type", []byte{binaryRecordV1, byte(fieldKey << 3), 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DecodeMetadata(tt.raw); err == nil {
				t.Error("DecodeMetadata succeeded, want error")
			}
		})
	}
}

func TestListObjectsAcrossMixedRecordFormats(t *testing.T) {
	testutil.SetupDB(t)

	for i := 0; i < 6; i++ {
		m := &Metadatas{Key: fmt.Sprintf("k%d", i), Size: int64(i), ETag: fmt.Sprintf("e%d", i), ChunkHashes: []string{liveTestHash(fmt.Sprint(i))}}
		if i%2 == 0 {
			if err := StoreMetadataInBucket("b", m); err != nil {
				t.Fatalf("StoreMetadataInBucket: %v", err)
			}
			continue
		}
		if err := database.LocalStore().Put(LocalMetadataStore{}.key("b", m.Key), mustJSON(t, m)); err != nil {
			t.Fatalf("Put legacy: %v", err)
		}
	}

	var sizes []int64
	err := LocalMetadataStore{}.ListRaw(metadataPrefix+"b/", func(_, v []byte) bool {
		entry, err := DecodeListEntry(v)
		if err != nil {
			t.Fatalf("DecodeListEntry: %v", err)
		}
		sizes = append(sizes, entry.Size)
		return true
	})
	if err != nil {
		t.Fatalf("ListRaw: %v", err)
	}
	if want := []int64{0, 1, 2, 3, 4, 5}; !reflect.DeepEqual(sizes, want) {
		t.Errorf("sizes: got=%v want=%v", sizes, want)
	}

	live, err := BuildLiveChunkSet()
	if err != nil {
		t.Fatalf("BuildLiveChunkSet: %v", err)
	}
	for i := 0; i < 6; i++ {
		if !live.MayContain(liveTestHash(fmt.Sprint(i))) {
			t.Errorf("chunk of k%d missing from live set", i)
		}
	}
}

func FuzzDecodeRecord(f *testing.F) {
	f.Add(encodeMetadata(fullMetadata()))
	f.Add(encodeMultipartHeader(fullMultipartHeader()))
	f.Add(encodeMultipartPart(fullMultipartPart()))
	f.Add([]byte(`{"key":"k","chunk_hashes":["a"]}`))
	f.Add([]byte{binaryRecordV1})

	f.Fuzz(func(t *testing.T, raw []byte) {
		if m, err := DecodeMetadata(raw); err == nil && isBinaryRecord(raw) {
			if _, err := DecodeMetadata(encodeMetadata(m)); err != nil {
				t.Fatalf("re-encoded record does not decode: %v", err)
			}
		}

		_, _ = DecodeListEntry(raw)
		_, _ = decodeMultipartHeader(raw)
		_, _ = decodeMultipartPart(raw)
		_, _ = decodeInlineRef(raw)
		_ = visitChunkRefs(raw, func(r chunkRef) { _ = r.String(); _ = r.bloomKey() })
	})
}
