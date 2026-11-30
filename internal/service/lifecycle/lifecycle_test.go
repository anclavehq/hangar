package lifecycle

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

type seed struct {
	key     string
	ageDays int
	size    int
	tags    []storage.Tag
}

func putOld(t *testing.T, name, key string, ageDays int) {
	t.Helper()
	putSeed(t, name, seed{key: key, ageDays: ageDays, size: 1})
}

func putSeed(t *testing.T, name string, s seed) {
	t.Helper()
	if _, err := object.PutObject(&object.PutObjectRequest{
		Bucket: name, Key: s.key,
		Body: bytes.NewReader(bytes.Repeat([]byte("x"), s.size)),
	}); err != nil {
		t.Fatalf("put %s: %v", s.key, err)
	}
	m, err := object.GetMetadata(name, s.key)
	if err != nil {
		t.Fatalf("get meta %s: %v", s.key, err)
	}
	m.CreatedAt = time.Now().Add(-time.Duration(s.ageDays) * 24 * time.Hour).UnixMilli()
	m.Tags = s.tags
	if err := storage.StoreMetadataInBucket(name, m); err != nil {
		t.Fatalf("store meta: %v", err)
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestLifecycleRun(t *testing.T) {
	tmpTag := []storage.Tag{{Key: "class", Value: "tmp"}}

	tests := []struct {
		name        string
		rules       []bucket.LifecycleRule
		seeds       []seed
		wantExpired int
		wantSurvive []string
	}{
		{
			name: "expires-by-prefix",
			rules: []bucket.LifecycleRule{
				{ID: "tmp", Enabled: true, Prefix: "tmp/", ExpirationDays: 7},
			},
			seeds:       []seed{{key: "tmp/a", ageDays: 10, size: 1}, {key: "tmp/b", ageDays: 2, size: 1}, {key: "keep/c", ageDays: 30, size: 1}},
			wantExpired: 1,
			wantSurvive: []string{"tmp/b", "keep/c"},
		},
		{
			name: "disabled-rule-noop",
			rules: []bucket.LifecycleRule{
				{ID: "x", Enabled: false, Prefix: "", ExpirationDays: 1},
			},
			seeds:       []seed{{key: "a", ageDays: 30, size: 1}},
			wantExpired: 0,
			wantSurvive: []string{"a"},
		},
		{
			name: "shortest-matching-expiration-wins",
			rules: []bucket.LifecycleRule{
				{ID: "all", Enabled: true, Prefix: "", ExpirationDays: 1},
				{ID: "logs", Enabled: true, Prefix: "logs/", ExpirationDays: 365},
			},
			seeds:       []seed{{key: "data", ageDays: 30, size: 1}, {key: "logs/2026", ageDays: 30, size: 1}},
			wantExpired: 2,
		},
		{
			name: "tag-only-rule-spares-untagged",
			rules: []bucket.LifecycleRule{
				{ID: "tmp", Enabled: true, Tags: tmpTag, ExpirationDays: 1},
			},
			seeds: []seed{
				{key: "tagged", ageDays: 5, size: 1, tags: tmpTag},
				{key: "untagged", ageDays: 5, size: 1},
				{key: "other-value", ageDays: 5, size: 1, tags: []storage.Tag{{Key: "class", Value: "keep"}}},
			},
			wantExpired: 1,
			wantSurvive: []string{"untagged", "other-value"},
		},
		{
			name: "size-range",
			rules: []bucket.LifecycleRule{
				{ID: "mid", Enabled: true, ObjectSizeGreaterThan: int64Ptr(2), ObjectSizeLessThan: int64Ptr(10), ExpirationDays: 1},
			},
			seeds: []seed{
				{key: "small", ageDays: 5, size: 2},
				{key: "mid", ageDays: 5, size: 5},
				{key: "large", ageDays: 5, size: 10},
			},
			wantExpired: 1,
			wantSurvive: []string{"small", "large"},
		},
		{
			name: "and-prefix-and-tags",
			rules: []bucket.LifecycleRule{
				{ID: "and", Enabled: true, Prefix: "tmp/", Tags: []storage.Tag{{Key: "a", Value: "1"}, {Key: "b", Value: "2"}}, ExpirationDays: 1},
			},
			seeds: []seed{
				{key: "tmp/both", ageDays: 5, size: 1, tags: []storage.Tag{{Key: "b", Value: "2"}, {Key: "a", Value: "1"}, {Key: "c", Value: "3"}}},
				{key: "tmp/one", ageDays: 5, size: 1, tags: []storage.Tag{{Key: "a", Value: "1"}}},
				{key: "keep/both", ageDays: 5, size: 1, tags: []storage.Tag{{Key: "a", Value: "1"}, {Key: "b", Value: "2"}}},
			},
			wantExpired: 1,
			wantSurvive: []string{"tmp/one", "keep/both"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "lcb"}); err != nil {
				t.Fatalf("create: %v", err)
			}
			if err := bucket.PutLifecycle("lcb", &bucket.LifecycleConfiguration{Rules: tt.rules}); err != nil {
				t.Fatalf("put cfg: %v", err)
			}
			for _, sd := range tt.seeds {
				putSeed(t, "lcb", sd)
			}

			stats, err := Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stats.ObjectsExpired != tt.wantExpired {
				t.Fatalf("expired=%d want=%d", stats.ObjectsExpired, tt.wantExpired)
			}
			for _, k := range tt.wantSurvive {
				if _, err := object.GetMetadata("lcb", k); err != nil {
					t.Fatalf("survivor %q missing: %v", k, err)
				}
			}
		})
	}
}

func TestExpireObjectsRevalidatesStaleCandidates(t *testing.T) {
	tests := []struct {
		name        string
		mutate      func(t *testing.T)
		wantExpired int
		wantSurvive bool
	}{
		{
			name:        "candidate unchanged is expired",
			mutate:      func(*testing.T) {},
			wantExpired: 1,
			wantSurvive: false,
		},
		{
			name: "candidate overwritten after the scan survives",
			mutate: func(t *testing.T) {
				if _, err := object.PutObject(&object.PutObjectRequest{
					Bucket: "lcb", Key: "tmp/a",
					Body: bytes.NewReader([]byte("fresh")),
				}); err != nil {
					t.Fatalf("overwrite: %v", err)
				}
			},
			wantExpired: 0,
			wantSurvive: true,
		},
		{
			name: "candidate deleted after the scan is skipped",
			mutate: func(t *testing.T) {
				if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: "lcb", Key: "tmp/a"}); err != nil {
					t.Fatalf("delete: %v", err)
				}
			},
			wantExpired: 0,
			wantSurvive: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "lcb"}); err != nil {
				t.Fatalf("create: %v", err)
			}
			cfg := &bucket.LifecycleConfiguration{Rules: []bucket.LifecycleRule{
				{ID: "tmp", Enabled: true, Prefix: "tmp/", ExpirationDays: 7},
			}}
			putOld(t, "lcb", "tmp/a", 10)

			candidates, _, err := scanExpiryCandidates("lcb", cfg, nil, expiryPageSize)
			if err != nil {
				t.Fatalf("scanExpiryCandidates: %v", err)
			}
			if len(candidates) != 1 {
				t.Fatalf("candidates=%v want one", candidates)
			}

			tt.mutate(t)

			expired := 0
			for _, key := range candidates {
				outcome, err := expireIfStillDue("lcb", key, cfg)
				if err != nil {
					t.Fatalf("expireIfStillDue: %v", err)
				}
				if outcome == outcomeObjectExpired {
					expired++
				}
			}

			if expired != tt.wantExpired {
				t.Errorf("expired=%d want=%d", expired, tt.wantExpired)
			}
			_, getErr := object.GetMetadata("lcb", "tmp/a")
			if survived := getErr == nil; survived != tt.wantSurvive {
				t.Errorf("object survived=%v want=%v", survived, tt.wantSurvive)
			}
		})
	}
}
