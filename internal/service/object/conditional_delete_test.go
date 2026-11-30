package object

import (
	"errors"
	"testing"

	bucketSvc "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestDeleteObjectIfMatch(t *testing.T) {
	tests := []struct {
		name        string
		versioned   bool
		seed        func(t *testing.T) string
		ifMatch     func(etag string) string
		byVersion   bool
		wantErr     error
		wantCurrent bool
	}{
		{
			name:    "matching etag deletes",
			seed:    func(t *testing.T) string { return putBody(t, "cdel", "k", "v1").ETag },
			ifMatch: func(etag string) string { return etag },
		},
		{
			name:    "quoted etag deletes",
			seed:    func(t *testing.T) string { return putBody(t, "cdel", "k", "v1").ETag },
			ifMatch: func(etag string) string { return `"` + stripETagQuotes(etag) + `"` },
		},
		{
			name:    "wildcard deletes an existing object",
			seed:    func(t *testing.T) string { return putBody(t, "cdel", "k", "v1").ETag },
			ifMatch: func(string) string { return "*" },
		},
		{
			name:        "different etag is refused",
			seed:        func(t *testing.T) string { return putBody(t, "cdel", "k", "v1").ETag },
			ifMatch:     func(string) string { return `"deadbeef"` },
			wantErr:     ErrPreconditionFailed,
			wantCurrent: true,
		},
		{
			name:    "missing key is not found",
			seed:    func(*testing.T) string { return "" },
			ifMatch: func(string) string { return "*" },
			wantErr: ErrPreconditionTargetNotFound,
		},
		{
			name:      "delete marker as current version is refused",
			versioned: true,
			seed: func(t *testing.T) string {
				putBody(t, "cdel", "k", "v1")
				if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "cdel", Key: "k"}); err != nil {
					t.Fatalf("seed delete marker: %v", err)
				}
				return ""
			},
			ifMatch: func(string) string { return "*" },
			wantErr: ErrPreconditionFailed,
		},
		{
			name:      "versioned delete adds a marker when the etag matches",
			versioned: true,
			seed:      func(t *testing.T) string { return putBody(t, "cdel", "k", "v1").ETag },
			ifMatch:   func(etag string) string { return etag },
		},
		{
			name:        "version delete checks the current version",
			versioned:   true,
			seed:        func(t *testing.T) string { return putBody(t, "cdel", "k", "v1").ETag },
			ifMatch:     func(string) string { return `"deadbeef"` },
			byVersion:   true,
			wantErr:     ErrPreconditionFailed,
			wantCurrent: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "cdel")
			if tt.versioned {
				if _, err := bucketSvc.UpdateVersioning("cdel", true); err != nil {
					t.Fatalf("UpdateVersioning: %v", err)
				}
			}

			etag := tt.seed(t)

			req := &DeleteObjectRequest{Bucket: "cdel", Key: "k", IfMatch: tt.ifMatch(etag)}
			if tt.byVersion {
				current, err := storage.GetMetadataFromBucket("cdel", "k")
				if err != nil {
					t.Fatalf("load current: %v", err)
				}
				req.VersionID = current.VersionID
			}

			_, err := DeleteObject(req)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("DeleteObject err=%v, want %v", err, tt.wantErr)
			}

			current, err := storage.GetMetadataFromBucket("cdel", "k")
			hasCurrent := err == nil && current != nil && !current.IsDeleteMarker
			if hasCurrent != tt.wantCurrent {
				t.Fatalf("current object present=%v, want %v", hasCurrent, tt.wantCurrent)
			}
		})
	}
}
