package object

import (
	"bytes"
	"context"
	"crypto/md5"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/anclavehq/hangar/pkg/sysinfo"
)

func uploadUnevenMultipart(t *testing.T, bucketName, key string, sse *SSERequest) []byte {
	t.Helper()

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: bucketName, Key: key, SSE: sse})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}

	parts := [][]byte{randBytes(t, 1500), randBytes(t, 2600), randBytes(t, 700)}
	var all []byte
	for i, p := range parts {
		if _, err := UploadPart(&UploadPartRequest{Bucket: bucketName, Key: key, UploadID: init.UploadID, PartNumber: i + 1, Body: bytes.NewReader(p), SSE: sse}); err != nil {
			t.Fatalf("UploadPart %d: %v", i+1, err)
		}
		all = append(all, p...)
	}

	if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: bucketName, Key: key, UploadID: init.UploadID, Parts: []int{1, 2, 3}}); err != nil {
		t.Fatalf("CompleteMultipart: %v", err)
	}
	return all
}

func TestCopyPreservesMultipartLayout(t *testing.T) {
	tests := []struct {
		name   string
		start  int64
		length int64
	}{
		{name: "range inside second part", start: 1500 + 1100, length: 900},
		{name: "range spanning second and third part", start: 1500 + 2500, length: 500},
		{name: "range in first part", start: 10, length: 1000},
	}

	testutil.SetupServer(t)
	setupMpuBucket(t, "cpbucket")
	want := uploadUnevenMultipart(t, "cpbucket", "src", nil)

	if _, err := CopyObject(&CopyObjectRequest{SrcBucket: "cpbucket", SrcKey: "src", DstBucket: "cpbucket", DstKey: "dst"}); err != nil {
		t.Fatalf("CopyObject: %v", err)
	}

	src, err := storage.GetMetadataFromBucket("cpbucket", "src")
	if err != nil {
		t.Fatalf("source metadata: %v", err)
	}
	dst, err := storage.GetMetadataFromBucket("cpbucket", "dst")
	if err != nil {
		t.Fatalf("copy metadata: %v", err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configured := int64(config.ChunkSize())
			if got, want := LocateChunk(dst, tc.start, configured), LocateChunk(src, tc.start, configured); got != want {
				t.Fatalf("copy locates offset %d at %+v, source at %+v", tc.start, got, want)
			}

			got := readRange(t, "cpbucket", "dst", nil, tc.start, tc.length)
			if !bytes.Equal(got, want[tc.start:tc.start+tc.length]) {
				t.Fatalf("copied object range %d+%d does not match source", tc.start, tc.length)
			}
		})
	}
}

func TestUploadPartCopyRangeFromMultipartSource(t *testing.T) {
	tests := []struct {
		name  string
		start int64
		end   int64
	}{
		{name: "range starting in second part", start: 1500 + 1030, end: 1500 + 2400},
		{name: "range starting in third part", start: 1500 + 2600 + 100, end: 1500 + 2600 + 650},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "upc")
			src := uploadUnevenMultipart(t, "upc", "src", nil)

			init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "upc", Key: "dst"})
			if err != nil {
				t.Fatalf("InitiateMultipart: %v", err)
			}
			if _, err := UploadPartCopy(&UploadPartCopyRequest{
				DstBucket: "upc", DstKey: "dst", UploadID: init.UploadID, PartNumber: 1,
				SrcBucket: "upc", SrcKey: "src",
				RangeStart: tc.start, RangeEnd: tc.end, HasRange: true,
			}); err != nil {
				t.Fatalf("UploadPartCopy: %v", err)
			}
			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "upc", Key: "dst", UploadID: init.UploadID, Parts: []int{1}}); err != nil {
				t.Fatalf("CompleteMultipart: %v", err)
			}

			got, err := GetObject(&GetObjectRequest{Bucket: "upc", Key: "dst"})
			if err != nil {
				t.Fatalf("GetObject: %v", err)
			}
			body, _ := io.ReadAll(got.Reader)
			if !bytes.Equal(body, src[tc.start:tc.end+1]) {
				t.Fatalf("part copy of bytes %d-%d does not match source", tc.start, tc.end)
			}
		})
	}
}

func cipherBody(t *testing.T, id string, plainLen int) []byte {
	t.Helper()
	stored, err := os.ReadFile(config.ChunkHashToPath(id))
	if err != nil {
		t.Fatalf("read chunk: %v", err)
	}
	end := len(stored) - 16
	return stored[end-plainLen : end]
}

func collidingNoncePrefix(t *testing.T) {
	t.Helper()
	prev := partNoncePrefixSource
	partNoncePrefixSource = func() ([]byte, error) { return []byte{1, 2, 3, 4}, nil }
	t.Cleanup(func() { partNoncePrefixSource = prev })
}

func TestReuploadedSSEPartNeverReusesNonce(t *testing.T) {
	tests := []struct {
		name            string
		sse             func(t *testing.T) *SSERequest
		collidingPrefix bool
	}{
		{name: "sse-s3", sse: func(t *testing.T) *SSERequest { setMaster(t); return &SSERequest{Algorithm: SSEAlgoS3} }},
		{name: "sse-c", sse: func(t *testing.T) *SSERequest { return customerSSE(t, randBytes(t, 32)) }},
		{name: "sse-s3 colliding nonce prefix", sse: func(t *testing.T) *SSERequest { setMaster(t); return &SSERequest{Algorithm: SSEAlgoS3} }, collidingPrefix: true},
		{name: "sse-c colliding nonce prefix", sse: func(t *testing.T) *SSERequest { return customerSSE(t, randBytes(t, 32)) }, collidingPrefix: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "nonce")
			sse := tc.sse(t)
			if tc.collidingPrefix {
				collidingNoncePrefix(t)
			}

			init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "nonce", Key: "k", SSE: sse})
			if err != nil {
				t.Fatalf("InitiateMultipart: %v", err)
			}

			first, second := randBytes(t, 800), randBytes(t, 800)
			var ciphertexts [][]byte
			for _, body := range [][]byte{first, second} {
				if _, err := UploadPart(&UploadPartRequest{Bucket: "nonce", Key: "k", UploadID: init.UploadID, PartNumber: 1, Body: bytes.NewReader(body), SSE: sse}); err != nil {
					t.Fatalf("UploadPart: %v", err)
				}
				part, err := storage.GetMultipartPart("nonce", "k", init.UploadID, 1)
				if err != nil {
					t.Fatalf("GetMultipartPart: %v", err)
				}
				ciphertexts = append(ciphertexts, cipherBody(t, part.ChunkHashes[0], len(body)))
			}

			sameKeystream := true
			for i := range first {
				if ciphertexts[0][i]^ciphertexts[1][i] != first[i]^second[i] {
					sameKeystream = false
					break
				}
			}
			if sameKeystream {
				t.Fatal("re-uploaded part reused the AES-GCM keystream of the first attempt")
			}

			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "nonce", Key: "k", UploadID: init.UploadID, Parts: []int{1}}); err != nil {
				t.Fatalf("CompleteMultipart: %v", err)
			}
			got, err := GetObject(&GetObjectRequest{Bucket: "nonce", Key: "k", SSE: sse})
			if err != nil {
				t.Fatalf("GetObject: %v", err)
			}
			body, err := io.ReadAll(got.Reader)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(body, second) {
				t.Fatal("completed object does not hold the second upload attempt")
			}
		})
	}
}

func TestUploadPartChecksDiskSpaceForPartSize(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "space")

	free := sysinfo.DiskFreeBytes(config.DataPath())
	if free <= 0 {
		t.Skip("free disk space unavailable on this platform")
	}

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "space", Key: "k"})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}

	config.SetDiskSafeguardForTest(free/2, 0, 0)
	t.Cleanup(func() { config.SetDiskSafeguardForTest(0, 0, 0) })

	tests := []struct {
		name          string
		contentLength int64
		wantErr       error
	}{
		{name: "small part fits", contentLength: 10, wantErr: nil},
		{name: "part larger than the free margin is refused", contentLength: free, wantErr: ErrInsufficientStorage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := UploadPart(&UploadPartRequest{Bucket: "space", Key: "k", UploadID: init.UploadID, PartNumber: 1, Body: bytes.NewReader([]byte("0123456789")), ContentLength: tc.contentLength})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("UploadPart(ContentLength=%d): err=%v want %v", tc.contentLength, err, tc.wantErr)
			}
		})
	}
}

func TestPrecomputedBodyMD5IsUsedForETag(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "md5")

	body := []byte("hello md5")
	sum := md5.Sum(body)
	calls := 0
	digest := func() []byte {
		calls++
		return sum[:]
	}

	res, err := PutObject(&PutObjectRequest{Bucket: "md5", Key: "k", Body: bytes.NewReader(body), ContentType: "text/plain", BodyMD5: digest})
	if err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if calls != 1 {
		t.Fatalf("precomputed digest used %d times, want 1", calls)
	}
	if res.ETag != quotedETag(sum[:]) {
		t.Fatalf("ETag=%s want %s", res.ETag, quotedETag(sum[:]))
	}
}

func TestPartsSealedWithoutKeySaltStayReadable(t *testing.T) {
	tests := []struct {
		name string
		sse  func(t *testing.T) *SSERequest
	}{
		{name: "sse-s3", sse: func(t *testing.T) *SSERequest { setMaster(t); return &SSERequest{Algorithm: SSEAlgoS3} }},
		{name: "sse-c", sse: func(t *testing.T) *SSERequest { return customerSSE(t, randBytes(t, 32)) }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "legacy")
			sse := tc.sse(t)

			init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "legacy", Key: "k", SSE: sse})
			if err != nil {
				t.Fatalf("InitiateMultipart: %v", err)
			}
			header, err := storage.GetMultipartHeader("legacy", "k", init.UploadID)
			if err != nil {
				t.Fatalf("GetMultipartHeader: %v", err)
			}

			legacyBody, saltedBody := randBytes(t, 900), randBytes(t, 700)

			uploadKey, err := uploadPartKey(context.Background(), header, &UploadPartRequest{PartNumber: 1, SSE: sse})
			if err != nil {
				t.Fatalf("uploadPartKey: %v", err)
			}
			prefix := []byte{9, 9, 9, 9}
			chunks, _, size, err := storage.ChunkAndHashOpts(bytes.NewReader(legacyBody), config.ChunksPath(), &storage.EncryptParams{Key: uploadKey, NoncePrefix: prefix, PartNumber: 1})
			if err != nil {
				t.Fatalf("seal legacy part: %v", err)
			}
			storage.UnpinChunks(chunks)
			legacyPart := &storage.MultipartPart{PartNumber: 1, Size: size, ETag: "\"0123456789abcdef0123456789abcdef\"", ChunkHashes: chunks, ChunkSize: int64(config.ChunkSize()), SSENoncePrefix: prefix}
			if err := storage.StoreMultipartPart("legacy", "k", init.UploadID, legacyPart); err != nil {
				t.Fatalf("StoreMultipartPart: %v", err)
			}

			if _, err := UploadPart(&UploadPartRequest{Bucket: "legacy", Key: "k", UploadID: init.UploadID, PartNumber: 2, Body: bytes.NewReader(saltedBody), SSE: sse}); err != nil {
				t.Fatalf("UploadPart: %v", err)
			}
			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "legacy", Key: "k", UploadID: init.UploadID, Parts: []int{1, 2}}); err != nil {
				t.Fatalf("CompleteMultipart: %v", err)
			}

			got, err := GetObject(&GetObjectRequest{Bucket: "legacy", Key: "k", SSE: sse})
			if err != nil {
				t.Fatalf("GetObject: %v", err)
			}
			body, err := io.ReadAll(got.Reader)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(body, append(append([]byte{}, legacyBody...), saltedBody...)) {
				t.Fatal("object mixing unsalted and salted parts does not decrypt")
			}
		})
	}
}
