package bucket

import (
	"errors"
	"slices"
	"testing"

	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/internal/testutil"
)

func storeObject(t *testing.T, bucket string) {
	t.Helper()

	if err := storage.StoreMetadataInBucket(bucket, &storage.Metadatas{Key: "obj", ChunkHashes: []string{testChunkHash(bucket)}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}
}

func TestDeleteBucketRevokesBucketAccess(t *testing.T) {
	tests := []struct {
		name  string
		seed  func(t *testing.T, bucket string)
		force bool
	}{
		{name: "empty bucket", seed: func(*testing.T, string) {}, force: false},
		{name: "forced delete", seed: storeObject, force: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)

			for _, name := range []string{"gone", "kept"} {
				if _, err := CreateBucket(&CreateBucketRequest{Name: name}); err != nil {
					t.Fatalf("CreateBucket(%s): %v", name, err)
				}
			}

			goneToken, _, err := auth.CreateToken("gone", []string{auth.PermRead})
			if err != nil {
				t.Fatalf("CreateToken(gone): %v", err)
			}
			keptToken, _, err := auth.CreateToken("kept", []string{auth.PermRead})
			if err != nil {
				t.Fatalf("CreateToken(kept): %v", err)
			}

			sharedKey, err := auth.CreateS3Key([]string{auth.PermRead}, []string{"gone", "kept"})
			if err != nil {
				t.Fatalf("CreateS3Key(shared): %v", err)
			}
			soleKey, err := auth.CreateS3Key([]string{auth.PermRead}, []string{"gone"})
			if err != nil {
				t.Fatalf("CreateS3Key(sole): %v", err)
			}
			globalKey, err := auth.CreateS3Key([]string{auth.PermRead}, nil)
			if err != nil {
				t.Fatalf("CreateS3Key(global): %v", err)
			}

			tt.seed(t, "gone")
			if err := DeleteBucket(&DeleteBucketRequest{Name: "gone", Force: tt.force}); err != nil {
				t.Fatalf("DeleteBucket(gone): %v", err)
			}
			if _, err := CreateBucket(&CreateBucketRequest{Name: "gone"}); err != nil {
				t.Fatalf("CreateBucket(gone) again: %v", err)
			}

			if _, err := auth.VerifyToken(goneToken, "gone", auth.PermRead); !errors.Is(err, auth.ErrTokenNotFound) {
				t.Errorf("token of deleted bucket after recreate: err = %v, want %v", err, auth.ErrTokenNotFound)
			}
			if _, err := auth.VerifyToken(keptToken, "kept", auth.PermRead); err != nil {
				t.Errorf("token of untouched bucket: %v", err)
			}

			shared, err := auth.GetS3Key(sharedKey.AccessKeyID)
			if err != nil {
				t.Fatalf("GetS3Key(shared): %v", err)
			}
			if shared.AllowsBucket("gone") {
				t.Error("shared key regained access to the recreated bucket")
			}
			if !shared.AllowsBucket("kept") {
				t.Error("shared key lost access to the untouched bucket")
			}
			if !slices.Equal(shared.Buckets, []string{"kept"}) {
				t.Errorf("shared key buckets = %v, want [kept]", shared.Buckets)
			}

			sole, err := auth.GetS3Key(soleKey.AccessKeyID)
			if err != nil {
				t.Fatalf("GetS3Key(sole): %v", err)
			}
			if !sole.BucketsRevoked {
				t.Error("key whose only bucket was deleted is not marked as revoked")
			}
			for _, name := range []string{"gone", "kept", "other"} {
				if sole.AllowsBucket(name) {
					t.Errorf("key whose only bucket was deleted allows bucket %s", name)
				}
			}

			global, err := auth.GetS3Key(globalKey.AccessKeyID)
			if err != nil {
				t.Fatalf("GetS3Key(global): %v", err)
			}
			if global.BucketsRevoked || !global.AllowsBucket("gone") {
				t.Error("all-buckets key lost access after a bucket delete")
			}
		})
	}
}

func TestDeleteBucketRevokedKeyListedAsRevoked(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "gone"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	key, err := auth.CreateS3Key([]string{auth.PermRead}, []string{"gone"})
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}

	if err := DeleteBucket(&DeleteBucketRequest{Name: "gone"}); err != nil {
		t.Fatalf("DeleteBucket: %v", err)
	}

	keys, err := auth.ListS3Keys()
	if err != nil {
		t.Fatalf("ListS3Keys: %v", err)
	}
	idx := slices.IndexFunc(keys, func(k auth.S3Key) bool { return k.AccessKeyID == key.AccessKeyID })
	if idx < 0 {
		t.Fatal("revoked key missing from list")
	}
	if !keys[idx].BucketsRevoked || len(keys[idx].Buckets) != 0 {
		t.Errorf("listed key = %+v, want revoked with no buckets", keys[idx])
	}
}
