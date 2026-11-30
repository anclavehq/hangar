package object

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	bucketSvc "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func scannedUsage(t *testing.T, bucketName string) (int64, int64) {
	t.Helper()

	prefix := []byte("metadata:" + bucketName + "/")
	it, err := database.LocalStore().NewIteratorWithPrefix(prefix)
	if err != nil {
		t.Fatalf("iterate %s: %v", bucketName, err)
	}
	defer it.Close()

	var size, objects int64
	for it.First(); it.Valid(); it.Next() {
		entry, err := storage.DecodeListEntry(it.Value())
		if err != nil {
			continue
		}
		size += entry.Size
		objects++
	}
	return size, objects
}

func assertBucketUsageMatchesScan(t *testing.T, bucketName string) {
	t.Helper()

	gotBytes, gotObjects, err := bucketSvc.GetUsage(bucketName)
	if err != nil {
		t.Fatalf("GetUsage %s: %v", bucketName, err)
	}
	wantBytes, wantObjects := scannedUsage(t, bucketName)
	if gotBytes != wantBytes || gotObjects != wantObjects {
		t.Fatalf("bucket %s usage = (%d bytes, %d objects), full scan = (%d, %d)", bucketName, gotBytes, gotObjects, wantBytes, wantObjects)
	}
}

func setupUsageBucket(t *testing.T, name string, versioning string) {
	t.Helper()
	testutil.SetupServer(t)
	if err := storage.BackfillUsageCounters(); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	setupMpuBucket(t, name)
	switch versioning {
	case "enabled":
		if _, err := bucketSvc.UpdateVersioning(name, true); err != nil {
			t.Fatalf("enable versioning: %v", err)
		}
	case "suspended":
		if _, err := bucketSvc.UpdateVersioning(name, true); err != nil {
			t.Fatalf("enable versioning: %v", err)
		}
		if _, err := bucketSvc.UpdateVersioning(name, false); err != nil {
			t.Fatalf("suspend versioning: %v", err)
		}
	}
}

type objectUsageOp func(rng *rand.Rand, bucketName, key string) error

func objectUsageOps() map[string]objectUsageOp {
	body := func(rng *rand.Rand) []byte {
		return bytes.Repeat([]byte("u"), 1+rng.IntN(3000))
	}

	return map[string]objectUsageOp{
		"put": func(rng *rand.Rand, bucketName, key string) error {
			b := body(rng)
			_, err := PutObject(&PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader(b), ContentLength: int64(len(b))})
			return err
		},
		"delete": func(rng *rand.Rand, bucketName, key string) error {
			_, err := DeleteObject(&DeleteObjectRequest{Bucket: bucketName, Key: key})
			if errors.Is(err, ErrObjectNotFound) {
				return nil
			}
			return err
		},
		"delete current version": func(rng *rand.Rand, bucketName, key string) error {
			current, err := storage.GetMetadataFromBucket(bucketName, key)
			if errors.Is(err, storage.ErrMetadataNotFound) {
				return nil
			}
			if err != nil {
				return err
			}

			versionID := current.VersionID
			if versionID == "" {
				versionID = NullVersionID
			}
			_, err = DeleteObject(&DeleteObjectRequest{Bucket: bucketName, Key: key, VersionID: versionID})
			if errors.Is(err, ErrObjectNotFound) {
				return nil
			}
			return err
		},
		"copy": func(rng *rand.Rand, bucketName, key string) error {
			_, err := CopyObject(&CopyObjectRequest{SrcBucket: bucketName, SrcKey: key, DstBucket: bucketName, DstKey: key + "-copy"})
			if errors.Is(err, ErrCopySourceNotFound) {
				return nil
			}
			return err
		},
		"multipart": func(rng *rand.Rand, bucketName, key string) error {
			init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: bucketName, Key: key})
			if err != nil {
				return err
			}
			for part := 1; part <= 2; part++ {
				if _, err := UploadPart(&UploadPartRequest{Bucket: bucketName, Key: key, UploadID: init.UploadID, PartNumber: part, Body: bytes.NewReader(body(rng))}); err != nil {
					return err
				}
			}
			_, err = CompleteMultipart(&CompleteMultipartRequest{Bucket: bucketName, Key: key, UploadID: init.UploadID, Parts: []int{1, 2}})
			return err
		},
	}
}

func TestBucketUsageMatchesScanAfterObjectOperations(t *testing.T) {
	ops := objectUsageOps()
	names := []string{"put", "delete", "delete current version", "copy", "multipart"}

	for _, versioning := range []string{"unversioned", "enabled", "suspended"} {
		t.Run(versioning, func(t *testing.T) {
			setupUsageBucket(t, "usage", versioning)
			rng := rand.New(rand.NewPCG(42, uint64(len(versioning))))

			for step := range 150 {
				name := names[rng.IntN(len(names))]
				key := fmt.Sprintf("obj-%d", rng.IntN(8))
				if err := ops[name](rng, "usage", key); err != nil {
					t.Fatalf("step %d %s %s: %v", step, name, key, err)
				}
				assertBucketUsageMatchesScan(t, "usage")
			}
		})
	}
}

func TestQuotaUsesCountersAndForceDeleteClearsThem(t *testing.T) {
	setupUsageBucket(t, "quota", "unversioned")
	if _, err := bucketSvc.UpdateQuota("quota", 0, 2); err != nil {
		t.Fatalf("set quota: %v", err)
	}

	for _, key := range []string{"a", "b"} {
		if _, err := PutObject(&PutObjectRequest{Bucket: "quota", Key: key, Body: bytes.NewReader([]byte("x")), ContentLength: 1}); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	if _, err := PutObject(&PutObjectRequest{Bucket: "quota", Key: "c", Body: bytes.NewReader([]byte("x")), ContentLength: 1}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("third put err=%v, want ErrQuotaExceeded", err)
	}

	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "quota", Key: "a"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := PutObject(&PutObjectRequest{Bucket: "quota", Key: "c", Body: bytes.NewReader([]byte("x")), ContentLength: 1}); err != nil {
		t.Fatalf("put after delete: %v", err)
	}

	if err := bucketSvc.DeleteBucket(&bucketSvc.DeleteBucketRequest{Name: "quota", Force: true}); err != nil {
		t.Fatalf("force delete: %v", err)
	}
	setupMpuBucket(t, "quota")

	gotBytes, gotObjects, err := bucketSvc.GetUsage("quota")
	if err != nil {
		t.Fatalf("usage of recreated bucket: %v", err)
	}
	if gotBytes != 0 || gotObjects != 0 {
		t.Fatalf("recreated bucket usage = (%d, %d), want empty", gotBytes, gotObjects)
	}
}

func TestQuotaRequiresContentLength(t *testing.T) {
	setupUsageBucket(t, "quotalen", "unversioned")
	if _, err := bucketSvc.UpdateQuota("quotalen", 1000, 0); err != nil {
		t.Fatalf("set quota: %v", err)
	}

	_, err := PutObject(&PutObjectRequest{Bucket: "quotalen", Key: "x", Body: bytes.NewReader([]byte("hi"))})
	if !errors.Is(err, ErrLengthRequired) {
		t.Fatalf("put without length err=%v, want ErrLengthRequired", err)
	}
}
