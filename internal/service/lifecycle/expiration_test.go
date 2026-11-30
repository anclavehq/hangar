package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func midnightUTC(offsetDays int) *time.Time {
	d := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, offsetDays)
	return &d
}

func TestLifecycleExpirationDate(t *testing.T) {
	tests := []struct {
		name        string
		date        *time.Time
		wantExpired int
	}{
		{name: "date in the past expires fresh objects", date: midnightUTC(-1), wantExpired: 2},
		{name: "date in the future keeps old objects", date: midnightUTC(2), wantExpired: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "lcd"}); err != nil {
				t.Fatalf("create: %v", err)
			}
			cfg := &bucket.LifecycleConfiguration{Rules: []bucket.LifecycleRule{{ID: "d", Enabled: true, Prefix: "tmp/", ExpirationDate: tt.date}}}
			if err := bucket.PutLifecycle("lcd", cfg); err != nil {
				t.Fatalf("put cfg: %v", err)
			}

			putSeed(t, "lcd", seed{key: "tmp/fresh", ageDays: 0, size: 1})
			putSeed(t, "lcd", seed{key: "tmp/old", ageDays: 400, size: 1})
			putSeed(t, "lcd", seed{key: "keep/old", ageDays: 400, size: 1})

			stats, err := Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stats.ObjectsExpired != tt.wantExpired {
				t.Fatalf("expired=%d want=%d", stats.ObjectsExpired, tt.wantExpired)
			}
			if _, err := object.GetMetadata("lcd", "keep/old"); err != nil {
				t.Fatalf("keep/old must survive: %v", err)
			}
		})
	}
}

func setupVersionedBucket(t *testing.T, name string) {
	t.Helper()
	testutil.SetupServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := bucket.UpdateVersioning(name, true); err != nil {
		t.Fatalf("enable versioning: %v", err)
	}
}

func putVersion(t *testing.T, bucketName, key string) string {
	t.Helper()
	res, err := object.PutObject(&object.PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader([]byte("v"))})
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return res.VersionID
}

func ageCurrent(t *testing.T, bucketName, key string, ageDays int) {
	t.Helper()
	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		t.Fatalf("get current %s: %v", key, err)
	}
	m.CreatedAt = time.Now().Add(-time.Duration(ageDays) * 24 * time.Hour).UnixMilli()
	if err := storage.StoreMetadataInBucket(bucketName, m); err != nil {
		t.Fatalf("store current %s: %v", key, err)
	}
}

func TestLifecycleExpiredObjectDeleteMarker(t *testing.T) {
	tests := []struct {
		name        string
		rule        bucket.LifecycleRule
		keepVersion bool
		markerAge   int
		wantRemoved int
		wantKeyGone bool
	}{
		{
			name:        "lone marker is removed",
			rule:        bucket.LifecycleRule{ID: "m", Enabled: true, ExpiredObjectDeleteMarker: true},
			wantRemoved: 1,
			wantKeyGone: true,
		},
		{
			name:        "marker hiding a version is kept",
			rule:        bucket.LifecycleRule{ID: "m", Enabled: true, ExpiredObjectDeleteMarker: true},
			keepVersion: true,
			wantRemoved: 0,
		},
		{
			name:        "days rule removes an old lone marker",
			rule:        bucket.LifecycleRule{ID: "d", Enabled: true, ExpirationDays: 3},
			markerAge:   5,
			wantRemoved: 1,
			wantKeyGone: true,
		},
		{
			name:        "days rule keeps a young lone marker",
			rule:        bucket.LifecycleRule{ID: "d", Enabled: true, ExpirationDays: 3},
			markerAge:   1,
			wantRemoved: 0,
		},
		{
			name:        "marker outside the rule prefix is kept",
			rule:        bucket.LifecycleRule{ID: "m", Enabled: true, Prefix: "other/", ExpiredObjectDeleteMarker: true},
			wantRemoved: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupVersionedBucket(t, "lcm")

			versionID := putVersion(t, "lcm", "doc")
			if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: "lcm", Key: "doc"}); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if !tt.keepVersion {
				if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: "lcm", Key: "doc", VersionID: versionID}); err != nil {
					t.Fatalf("delete version: %v", err)
				}
			}
			ageCurrent(t, "lcm", "doc", tt.markerAge)

			if err := bucket.PutLifecycle("lcm", &bucket.LifecycleConfiguration{Rules: []bucket.LifecycleRule{tt.rule}}); err != nil {
				t.Fatalf("put cfg: %v", err)
			}

			stats, err := Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stats.DeleteMarkersRemoved != tt.wantRemoved {
				t.Fatalf("markers removed=%d want=%d", stats.DeleteMarkersRemoved, tt.wantRemoved)
			}
			if stats.ObjectsExpired != 0 {
				t.Fatalf("objects expired=%d want 0", stats.ObjectsExpired)
			}

			_, err = storage.GetMetadataFromBucket("lcm", "doc")
			if gone := errors.Is(err, storage.ErrMetadataNotFound); gone != tt.wantKeyGone {
				t.Fatalf("key gone=%v want=%v (err=%v)", gone, tt.wantKeyGone, err)
			}

			versions, err := storage.ListObjectVersions("lcm", "doc")
			if err != nil {
				t.Fatalf("list versions: %v", err)
			}
			if tt.wantKeyGone && len(versions) != 0 {
				t.Fatalf("versions left=%d want 0", len(versions))
			}
		})
	}
}
