package bucket

import (
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

func TestGetBucketReflectsLatestStoredState(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T)
		check  func(t *testing.T, got *BucketInfo, err error)
	}{
		{
			name: "versioning change is visible on the next lookup",
			change: func(t *testing.T) {
				if _, err := UpdateVersioning("cached", true); err != nil {
					t.Fatalf("UpdateVersioning: %v", err)
				}
			},
			check: func(t *testing.T, got *BucketInfo, err error) {
				if err != nil || !got.VersioningEnabled {
					t.Fatalf("got %+v, %v; want versioning enabled", got, err)
				}
			},
		},
		{
			name: "deleted bucket is not found on the next lookup",
			change: func(t *testing.T) {
				if err := DeleteBucket(&DeleteBucketRequest{Name: "cached"}); err != nil {
					t.Fatalf("DeleteBucket: %v", err)
				}
			},
			check: func(t *testing.T, _ *BucketInfo, err error) {
				if err == nil {
					t.Fatal("lookup of a deleted bucket succeeded")
				}
			},
		},
		{
			name: "mutating a returned bucket does not leak into later lookups",
			change: func(t *testing.T) {
				got, err := GetBucket("cached")
				if err != nil {
					t.Fatalf("GetBucket: %v", err)
				}
				got.Public = true
			},
			check: func(t *testing.T, got *BucketInfo, err error) {
				if err != nil || got.Public {
					t.Fatalf("got %+v, %v; want the stored private bucket", got, err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)

			if _, err := CreateBucket(&CreateBucketRequest{Name: "cached"}); err != nil {
				t.Fatalf("CreateBucket: %v", err)
			}
			if _, err := GetBucket("cached"); err != nil {
				t.Fatalf("warm lookup: %v", err)
			}

			tc.change(t)

			got, err := GetBucket("cached")
			tc.check(t, got, err)
		})
	}
}
