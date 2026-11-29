package auth

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/testutil"
)

func TestRevokeBucketAccess(t *testing.T) {
	tests := []struct {
		name        string
		buckets     []string
		wantBuckets []string
		wantRevoked bool
		wantGone    bool
	}{
		{name: "other buckets kept", buckets: []string{"gone", "kept"}, wantBuckets: []string{"kept"}},
		{name: "last bucket removed grants nothing", buckets: []string{"gone"}, wantBuckets: []string{}, wantRevoked: true},
		{name: "all-buckets key untouched", buckets: nil, wantBuckets: []string{}, wantGone: true},
		{name: "unrelated key untouched", buckets: []string{"kept"}, wantBuckets: []string{"kept"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			config.SetMasterKeyForTest(bytes.Repeat([]byte{7}, 32))
			t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

			key, err := CreateS3Key([]string{PermRead}, tt.buckets)
			if err != nil {
				t.Fatalf("CreateS3Key: %v", err)
			}

			goneToken, _, err := CreateToken("gone", []string{PermRead})
			if err != nil {
				t.Fatalf("CreateToken(gone): %v", err)
			}
			keptToken, _, err := CreateToken("kept", []string{PermRead})
			if err != nil {
				t.Fatalf("CreateToken(kept): %v", err)
			}

			if _, err := GetS3Key(key.AccessKeyID); err != nil {
				t.Fatalf("warm s3 key cache: %v", err)
			}

			if err := RevokeBucketAccess("gone", database.LocalStore().ApplyBatch); err != nil {
				t.Fatalf("RevokeBucketAccess: %v", err)
			}

			got, err := GetS3Key(key.AccessKeyID)
			if err != nil {
				t.Fatalf("GetS3Key: %v", err)
			}
			if !slices.Equal(got.Buckets, tt.wantBuckets) || got.BucketsRevoked != tt.wantRevoked {
				t.Errorf("key buckets=%v revoked=%v, want %v %v", got.Buckets, got.BucketsRevoked, tt.wantBuckets, tt.wantRevoked)
			}
			if got.SecretKey != key.SecretKey {
				t.Error("secret changed while rewriting the key")
			}
			if got.AllowsBucket("gone") != tt.wantGone {
				t.Errorf("AllowsBucket(gone) = %v, want %v", !tt.wantGone, tt.wantGone)
			}

			if _, err := VerifyToken(goneToken, "gone", PermRead); !errors.Is(err, ErrTokenNotFound) {
				t.Errorf("token of revoked bucket: err = %v, want %v", err, ErrTokenNotFound)
			}
			if _, err := VerifyToken(keptToken, "kept", PermRead); err != nil {
				t.Errorf("token of other bucket: %v", err)
			}
		})
	}
}

func TestRevokeBucketAccessCommitFailureKeepsAccess(t *testing.T) {
	testutil.SetupDB(t)

	key, err := CreateS3Key([]string{PermRead}, []string{"gone"})
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}

	errCommit := errors.New("commit failed")
	err = RevokeBucketAccess("gone", func([]database.BatchOp) error { return errCommit })
	if !errors.Is(err, errCommit) {
		t.Fatalf("RevokeBucketAccess: err = %v, want %v", err, errCommit)
	}

	got, err := GetS3Key(key.AccessKeyID)
	if err != nil {
		t.Fatalf("GetS3Key: %v", err)
	}
	if !got.AllowsBucket("gone") {
		t.Error("access revoked although the commit failed")
	}
}

func TestUpdateS3KeyClearsRevokedBuckets(t *testing.T) {
	testutil.SetupDB(t)

	key, err := CreateS3Key([]string{PermRead}, []string{"gone"})
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}
	if err := RevokeBucketAccess("gone", database.LocalStore().ApplyBatch); err != nil {
		t.Fatalf("RevokeBucketAccess: %v", err)
	}

	got, err := UpdateS3Key(key.AccessKeyID, []string{PermRead}, []string{"fresh"})
	if err != nil {
		t.Fatalf("UpdateS3Key: %v", err)
	}
	if got.BucketsRevoked || !got.AllowsBucket("fresh") || got.AllowsBucket("other") {
		t.Errorf("updated key = %+v, want scoped to fresh only", got)
	}
}
