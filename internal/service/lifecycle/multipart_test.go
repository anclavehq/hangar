package lifecycle

import (
	"context"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestAbortStaleMultipartsHonoursEachRule(t *testing.T) {
	type upload struct {
		key       string
		ageDays   int
		wantAbort bool
	}

	tests := []struct {
		name    string
		rules   []bucket.LifecycleRule
		uploads []upload
	}{
		{
			name: "rule only aborts uploads under its prefix",
			rules: []bucket.LifecycleRule{
				{ID: "tmp", Enabled: true, Prefix: "tmp/", AbortMultipartAfterDays: 1},
			},
			uploads: []upload{
				{key: "tmp/a", ageDays: 3, wantAbort: true},
				{key: "keep/b", ageDays: 30, wantAbort: false},
			},
		},
		{
			name: "each rule applies its own delay",
			rules: []bucket.LifecycleRule{
				{ID: "fast", Enabled: true, Prefix: "fast/", AbortMultipartAfterDays: 1},
				{ID: "slow", Enabled: true, Prefix: "slow/", AbortMultipartAfterDays: 10},
			},
			uploads: []upload{
				{key: "fast/a", ageDays: 3, wantAbort: true},
				{key: "slow/b", ageDays: 3, wantAbort: false},
				{key: "slow/c", ageDays: 11, wantAbort: true},
			},
		},
		{
			name: "disabled rule aborts nothing",
			rules: []bucket.LifecycleRule{
				{ID: "off", Enabled: false, AbortMultipartAfterDays: 1},
				{ID: "exp", Enabled: true, ExpirationDays: 100},
			},
			uploads: []upload{
				{key: "a", ageDays: 30, wantAbort: false},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "lcu"}); err != nil {
				t.Fatalf("create: %v", err)
			}
			if err := bucket.PutLifecycle("lcu", &bucket.LifecycleConfiguration{Rules: tt.rules}); err != nil {
				t.Fatalf("put cfg: %v", err)
			}

			uploadIDs := make([]string, len(tt.uploads))
			wantAborted := 0
			for i, u := range tt.uploads {
				res, err := object.InitiateMultipart(&object.InitiateMultipartRequest{Bucket: "lcu", Key: u.key})
				if err != nil {
					t.Fatalf("initiate %s: %v", u.key, err)
				}
				h, err := storage.GetMultipartHeader("lcu", u.key, res.UploadID)
				if err != nil {
					t.Fatalf("get header %s: %v", u.key, err)
				}
				h.CreatedAt = daysAgo(u.ageDays)
				if err := storage.StoreMultipartHeader(h); err != nil {
					t.Fatalf("store header %s: %v", u.key, err)
				}
				uploadIDs[i] = res.UploadID
				if u.wantAbort {
					wantAborted++
				}
			}

			stats, err := Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stats.MultipartsAborted != wantAborted {
				t.Fatalf("aborted=%d want=%d", stats.MultipartsAborted, wantAborted)
			}

			for i, u := range tt.uploads {
				_, err := storage.GetMultipartHeader("lcu", u.key, uploadIDs[i])
				if aborted := err != nil; aborted != u.wantAbort {
					t.Fatalf("%s aborted=%v want=%v (err=%v)", u.key, aborted, u.wantAbort, err)
				}
			}
		})
	}
}
