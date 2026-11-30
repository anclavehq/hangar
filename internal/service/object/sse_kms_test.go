package object

import (
	"bytes"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/testutil"
)

func kmsSSE(keyID string) *SSERequest {
	return &SSERequest{Algorithm: SSEAlgoKMS, KMSKeyID: keyID}
}

func createKMSKey(t *testing.T, id string) {
	t.Helper()
	if _, err := sse.CreateKMSKey(id, ""); err != nil {
		t.Fatalf("create kms key %s: %v", id, err)
	}
}

func TestPutGetSSEKMSRoundtrip(t *testing.T) {
	tests := []struct {
		name      string
		createKey string
		put       *SSERequest
		wantKeyID string
		size      int
	}{
		{name: "default key small", put: kmsSSE(""), wantKeyID: sse.DefaultKMSKeyID, size: 300},
		{name: "default key multi-chunk", put: kmsSSE(""), wantKeyID: sse.DefaultKMSKeyID, size: 1024*3 + 9},
		{name: "named key", createKey: "app", put: kmsSSE("app"), wantKeyID: "app", size: 2048},
		{
			name:      "context and bucket key",
			createKey: "ctx",
			put:       &SSERequest{Algorithm: SSEAlgoKMS, KMSKeyID: "ctx", Context: "eyJhIjoiYiJ9", BucketKeyEnabled: true},
			wantKeyID: "ctx",
			size:      700,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setMaster(t)
			if tt.createKey != "" {
				createKMSKey(t, tt.createKey)
			}

			body := randBytes(t, tt.size)
			res, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj", Body: bytes.NewReader(body), SSE: tt.put})
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}
			want := SSEResult{SSEAlgorithm: SSEAlgoKMS, SSEKMSKeyID: tt.wantKeyID, SSEContext: tt.put.Context, SSEBucketKeyEnabled: tt.put.BucketKeyEnabled}
			if res.SSEResult != want {
				t.Fatalf("put result=%+v want %+v", res.SSEResult, want)
			}

			m, err := GetMetadata("b", "obj")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if m.SSEAlgorithm != SSEAlgoKMS || m.SSEKeyID != tt.wantKeyID || SSEResultOf(m) != want {
				t.Fatalf("metadata algo=%q key=%q result=%+v", m.SSEAlgorithm, m.SSEKeyID, SSEResultOf(m))
			}

			if got := readObject(t, "b", "obj"); !bytes.Equal(got, body) {
				t.Fatalf("roundtrip mismatch: got %d bytes want %d", len(got), len(body))
			}
		})
	}
}

func TestSSEKMSKeyErrors(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T)
		put     *SSERequest
		wantErr error
	}{
		{name: "unknown key", put: kmsSSE("missing"), wantErr: ErrSSEKMSKeyNotFound},
		{
			name: "disabled key",
			setup: func(t *testing.T) {
				createKMSKey(t, "off")
				if _, err := sse.DisableKMSKey("off"); err != nil {
					t.Fatalf("disable: %v", err)
				}
			},
			put:     kmsSSE("off"),
			wantErr: ErrSSEKMSKeyDisabled,
		},
		{
			name:    "master key missing",
			setup:   func(t *testing.T) { config.SetMasterKeyForTest(nil) },
			put:     kmsSSE(""),
			wantErr: ErrSSEMasterKeyMissing,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setMaster(t)
			if tt.setup != nil {
				tt.setup(t)
			}

			_, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj", Body: bytes.NewReader([]byte("data")), SSE: tt.put})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want %v", err, tt.wantErr)
			}
		})
	}
}

func TestSSEKMSDisabledKeyBlocksRead(t *testing.T) {
	testutil.SetupServer(t)
	setMaster(t)
	createKMSKey(t, "app")

	body := randBytes(t, 512)
	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj", Body: bytes.NewReader(body), SSE: kmsSSE("app")}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}

	if _, err := sse.DisableKMSKey("app"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := GetObject(&GetObjectRequest{Bucket: "b", Key: "obj"}); !errors.Is(err, ErrSSEKMSKeyDisabled) {
		t.Fatalf("get with disabled key err=%v want ErrSSEKMSKeyDisabled", err)
	}

	if _, err := sse.EnableKMSKey("app"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := readObject(t, "b", "obj"); !bytes.Equal(got, body) {
		t.Fatal("payload mismatch after re-enabling the key")
	}
}

func TestSSEKMSObjectsAreNotDeduplicated(t *testing.T) {
	testutil.SetupServer(t)
	setMaster(t)

	body := randBytes(t, 2048)
	for _, key := range []string{"one", "two"} {
		if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: key, Body: bytes.NewReader(body), SSE: kmsSSE("")}); err != nil {
			t.Fatalf("PutObject %s: %v", key, err)
		}
	}

	one, err := GetMetadata("b", "one")
	if err != nil {
		t.Fatalf("GetMetadata one: %v", err)
	}
	two, err := GetMetadata("b", "two")
	if err != nil {
		t.Fatalf("GetMetadata two: %v", err)
	}
	for i := range one.ChunkHashes {
		if one.ChunkHashes[i] == two.ChunkHashes[i] {
			t.Fatalf("chunk %d shared between two kms objects", i)
		}
	}
}

func TestSSEKMSMultipart(t *testing.T) {
	testutil.SetupServer(t)
	setMaster(t)
	setupMpuBucket(t, "kmsmpu")
	createKMSKey(t, "mpu")

	init, err := InitiateMultipart(&InitiateMultipartRequest{
		Bucket: "kmsmpu",
		Key:    "big",
		SSE:    &SSERequest{Algorithm: SSEAlgoKMS, KMSKeyID: "mpu", Context: "eyJ4IjoieSJ9", BucketKeyEnabled: true},
	})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}
	want := SSEResult{SSEAlgorithm: SSEAlgoKMS, SSEKMSKeyID: "mpu", SSEContext: "eyJ4IjoieSJ9", SSEBucketKeyEnabled: true}
	if init.SSEResult != want {
		t.Fatalf("initiate result=%+v want %+v", init.SSEResult, want)
	}

	parts := [][]byte{randBytes(t, 2500), randBytes(t, 1100)}
	var whole []byte
	for i, p := range parts {
		whole = append(whole, p...)
		res, err := UploadPart(&UploadPartRequest{Bucket: "kmsmpu", Key: "big", UploadID: init.UploadID, PartNumber: i + 1, Body: bytes.NewReader(p)})
		if err != nil {
			t.Fatalf("UploadPart %d: %v", i+1, err)
		}
		if res.SSEResult != want {
			t.Fatalf("part %d result=%+v", i+1, res.SSEResult)
		}
	}

	res, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "kmsmpu", Key: "big", UploadID: init.UploadID, Parts: []int{1, 2}})
	if err != nil {
		t.Fatalf("CompleteMultipart: %v", err)
	}
	if res.SSEResult != want {
		t.Fatalf("complete result=%+v want %+v", res.SSEResult, want)
	}

	if got := readObject(t, "kmsmpu", "big"); !bytes.Equal(got, whole) {
		t.Fatalf("multipart roundtrip mismatch: got %d bytes want %d", len(got), len(whole))
	}
}

func TestSSEKMSCopy(t *testing.T) {
	tests := []struct {
		name    string
		srcSSE  *SSERequest
		dstSSE  *SSERequest
		wantAlg string
		wantKey string
	}{
		{name: "plain into kms", dstSSE: kmsSSE("dst"), wantAlg: SSEAlgoKMS, wantKey: "dst"},
		{name: "kms into plain", srcSSE: kmsSSE("src"), wantAlg: SSEAlgoNone},
		{name: "kms into other kms key", srcSSE: kmsSSE("src"), dstSSE: kmsSSE("dst"), wantAlg: SSEAlgoKMS, wantKey: "dst"},
		{name: "sse-s3 into kms", srcSSE: &SSERequest{Algorithm: SSEAlgoS3}, dstSSE: kmsSSE("dst"), wantAlg: SSEAlgoKMS, wantKey: "dst"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setMaster(t)
			setupMpuBucket(t, "kmscopy")
			createKMSKey(t, "src")
			createKMSKey(t, "dst")

			body := randBytes(t, 1500)
			if _, err := PutObject(&PutObjectRequest{Bucket: "kmscopy", Key: "src", Body: bytes.NewReader(body), SSE: tt.srcSSE}); err != nil {
				t.Fatalf("PutObject: %v", err)
			}

			res, err := CopyObject(&CopyObjectRequest{SrcBucket: "kmscopy", SrcKey: "src", DstBucket: "kmscopy", DstKey: "dst", DstSSE: tt.dstSSE})
			if err != nil {
				t.Fatalf("CopyObject: %v", err)
			}
			if res.SSEAlgorithm != tt.wantAlg || res.SSEKMSKeyID != tt.wantKey {
				t.Fatalf("copy result=%+v want algo=%q key=%q", res.SSEResult, tt.wantAlg, tt.wantKey)
			}

			m, err := GetMetadata("kmscopy", "dst")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if m.SSEAlgorithm != tt.wantAlg || kmsKeyIDFor(m.SSEAlgorithm, m.SSEKeyID) != tt.wantKey {
				t.Fatalf("dst metadata algo=%q key=%q", m.SSEAlgorithm, m.SSEKeyID)
			}

			if got := readObject(t, "kmscopy", "dst"); !bytes.Equal(got, body) {
				t.Fatal("copy payload mismatch")
			}
		})
	}
}

func TestSSEKMSUploadPartCopy(t *testing.T) {
	testutil.SetupServer(t)
	setMaster(t)
	setupMpuBucket(t, "kmspc")
	createKMSKey(t, "src")
	createKMSKey(t, "dst")

	body := randBytes(t, 3000)
	if _, err := PutObject(&PutObjectRequest{Bucket: "kmspc", Key: "src", Body: bytes.NewReader(body), SSE: kmsSSE("src")}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "kmspc", Key: "dst", SSE: kmsSSE("dst")})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}

	res, err := UploadPartCopy(&UploadPartCopyRequest{DstBucket: "kmspc", DstKey: "dst", UploadID: init.UploadID, PartNumber: 1, SrcBucket: "kmspc", SrcKey: "src"})
	if err != nil {
		t.Fatalf("UploadPartCopy: %v", err)
	}
	if res.SSEAlgorithm != SSEAlgoKMS || res.SSEKMSKeyID != "dst" {
		t.Fatalf("part copy result=%+v", res.SSEResult)
	}

	if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "kmspc", Key: "dst", UploadID: init.UploadID, Parts: []int{1}}); err != nil {
		t.Fatalf("CompleteMultipart: %v", err)
	}
	if got := readObject(t, "kmspc", "dst"); !bytes.Equal(got, body) {
		t.Fatal("upload part copy payload mismatch")
	}
}

func TestSSEKMSBucketDefault(t *testing.T) {
	tests := []struct {
		name      string
		cfg       *bucket.EncryptionConfig
		put       *SSERequest
		wantAlgo  string
		wantKey   string
		wantBKey  bool
		createKey bool
	}{
		{name: "default kms without key", cfg: &bucket.EncryptionConfig{Algorithm: bucket.EncryptionKMS}, wantAlgo: SSEAlgoKMS, wantKey: sse.DefaultKMSKeyID},
		{name: "default kms with key and bucket key", cfg: &bucket.EncryptionConfig{Algorithm: bucket.EncryptionKMS, KMSKeyID: "bkey", BucketKeyEnabled: true}, createKey: true, wantAlgo: SSEAlgoKMS, wantKey: "bkey", wantBKey: true},
		{name: "request kms without key uses bucket key", cfg: &bucket.EncryptionConfig{Algorithm: bucket.EncryptionKMS, KMSKeyID: "bkey"}, createKey: true, put: kmsSSE(""), wantAlgo: SSEAlgoKMS, wantKey: "bkey"},
		{name: "request sse-s3 overrides kms default", cfg: &bucket.EncryptionConfig{Algorithm: bucket.EncryptionKMS, KMSKeyID: "bkey"}, createKey: true, put: &SSERequest{Algorithm: SSEAlgoS3}, wantAlgo: SSEAlgoS3},
		{name: "request kms on sse-s3 default", cfg: &bucket.EncryptionConfig{Algorithm: bucket.EncryptionAES256}, put: kmsSSE(""), wantAlgo: SSEAlgoKMS, wantKey: sse.DefaultKMSKeyID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setMaster(t)
			setupMpuBucket(t, "kmsdef")
			if tt.createKey {
				createKMSKey(t, "bkey")
			}
			if err := bucket.PutEncryption("kmsdef", tt.cfg); err != nil {
				t.Fatalf("PutEncryption: %v", err)
			}

			body := randBytes(t, 900)
			res, err := PutObject(&PutObjectRequest{Bucket: "kmsdef", Key: "obj", Body: bytes.NewReader(body), SSE: tt.put})
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}
			if res.SSEAlgorithm != tt.wantAlgo || res.SSEKMSKeyID != tt.wantKey || res.SSEBucketKeyEnabled != tt.wantBKey {
				t.Fatalf("result=%+v want algo=%q key=%q bucketKey=%v", res.SSEResult, tt.wantAlgo, tt.wantKey, tt.wantBKey)
			}

			if got := readObject(t, "kmsdef", "obj"); !bytes.Equal(got, body) {
				t.Fatal("payload mismatch")
			}
		})
	}
}

func TestSSEKMSBucketDefaultAppliesToMultipartAndCopy(t *testing.T) {
	testutil.SetupServer(t)
	setMaster(t)
	setupMpuBucket(t, "kmsall")
	if err := bucket.PutEncryption("kmsall", &bucket.EncryptionConfig{Algorithm: bucket.EncryptionKMS}); err != nil {
		t.Fatalf("PutEncryption: %v", err)
	}

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "kmsall", Key: "mpu"})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}
	if init.SSEAlgorithm != SSEAlgoKMS || init.SSEKMSKeyID != sse.DefaultKMSKeyID {
		t.Fatalf("initiate result=%+v", init.SSEResult)
	}

	if _, err := PutObject(&PutObjectRequest{Bucket: "kmsall", Key: "src", Body: bytes.NewReader([]byte("copy me"))}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	res, err := CopyObject(&CopyObjectRequest{SrcBucket: "kmsall", SrcKey: "src", DstBucket: "kmsall", DstKey: "dst"})
	if err != nil {
		t.Fatalf("CopyObject: %v", err)
	}
	if res.SSEAlgorithm != SSEAlgoKMS || res.SSEKMSKeyID != sse.DefaultKMSKeyID {
		t.Fatalf("copy result=%+v", res.SSEResult)
	}
}
