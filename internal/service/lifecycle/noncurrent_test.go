package lifecycle

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func daysAgo(days int) int64 {
	return time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
}

func TestLifecycleNoncurrentVersionExpiration(t *testing.T) {
	tests := []struct {
		name        string
		rule        bucket.LifecycleRule
		wantExpired int
		wantLeft    int
	}{
		{name: "every old noncurrent version", rule: bucket.LifecycleRule{ID: "n", Enabled: true, NoncurrentDays: 5}, wantExpired: 3, wantLeft: 1},
		{name: "only versions noncurrent long enough", rule: bucket.LifecycleRule{ID: "n", Enabled: true, NoncurrentDays: 15}, wantExpired: 2, wantLeft: 2},
		{name: "newest noncurrent versions are retained", rule: bucket.LifecycleRule{ID: "n", Enabled: true, NoncurrentDays: 5, NewerNoncurrentVersions: 2}, wantExpired: 1, wantLeft: 3},
		{name: "not noncurrent long enough", rule: bucket.LifecycleRule{ID: "n", Enabled: true, NoncurrentDays: 50}, wantExpired: 0, wantLeft: 4},
		{name: "prefix does not match", rule: bucket.LifecycleRule{ID: "n", Enabled: true, Prefix: "other/", NoncurrentDays: 1}, wantExpired: 0, wantLeft: 4},
		{name: "disabled rule", rule: bucket.LifecycleRule{ID: "n", Enabled: false, NoncurrentDays: 1}, wantExpired: 0, wantLeft: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupVersionedBucket(t, "lcn")

			ages := []int{40, 30, 20, 10}
			var currentID string
			for _, age := range ages {
				id := putVersion(t, "lcn", "doc")
				v, err := storage.GetObjectVersion("lcn", "doc", id)
				if err != nil {
					t.Fatalf("get version: %v", err)
				}
				v.CreatedAt = daysAgo(age)
				if err := storage.StoreObjectVersion("lcn", v); err != nil {
					t.Fatalf("store version: %v", err)
				}
				currentID = id
			}
			ageCurrent(t, "lcn", "doc", ages[len(ages)-1])

			if err := bucket.PutLifecycle("lcn", &bucket.LifecycleConfiguration{Rules: []bucket.LifecycleRule{tt.rule}}); err != nil {
				t.Fatalf("put cfg: %v", err)
			}

			stats, err := Run(context.Background())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stats.NoncurrentVersionsExpired != tt.wantExpired {
				t.Fatalf("noncurrent expired=%d want=%d", stats.NoncurrentVersionsExpired, tt.wantExpired)
			}

			versions, err := storage.ListObjectVersions("lcn", "doc")
			if err != nil {
				t.Fatalf("list versions: %v", err)
			}
			if len(versions) != tt.wantLeft {
				t.Fatalf("versions left=%d want=%d", len(versions), tt.wantLeft)
			}

			current, err := storage.GetMetadataFromBucket("lcn", "doc")
			if err != nil || current.VersionID != currentID {
				t.Fatalf("current changed: %+v err=%v", current, err)
			}
		})
	}
}

func TestDueNoncurrentVersions(t *testing.T) {
	at := time.Now()
	current := &storage.Metadatas{Key: "k", VersionID: "v4", CreatedAt: daysAgo(10)}
	versions := []*storage.Metadatas{
		{Key: "k", VersionID: "v1", CreatedAt: daysAgo(40)},
		{Key: "k", VersionID: "v4", CreatedAt: daysAgo(10)},
		{Key: "k", VersionID: "v3", CreatedAt: daysAgo(20)},
		{Key: "k", VersionID: "v2", CreatedAt: daysAgo(30), Size: 100},
	}

	tests := []struct {
		name  string
		rules []bucket.LifecycleRule
		want  []string
	}{
		{name: "age counts from the successor", rules: []bucket.LifecycleRule{{Enabled: true, NoncurrentDays: 15}}, want: []string{"v2", "v1"}},
		{name: "retain newest", rules: []bucket.LifecycleRule{{Enabled: true, NoncurrentDays: 1, NewerNoncurrentVersions: 1}}, want: []string{"v2", "v1"}},
		{name: "size filter", rules: []bucket.LifecycleRule{{Enabled: true, NoncurrentDays: 1, ObjectSizeGreaterThan: int64Ptr(50)}}, want: []string{"v2"}},
		{name: "current expiration rule ignored", rules: []bucket.LifecycleRule{{Enabled: true, ExpirationDays: 1}}, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dueNoncurrentVersions(&bucket.LifecycleConfiguration{Rules: tt.rules}, current, versions, at)

			var ids []string
			for _, c := range got {
				if c.currentVersionID != "v4" {
					t.Fatalf("candidate %s pinned to current %s", c.versionID, c.currentVersionID)
				}
				ids = append(ids, c.versionID)
			}
			if !slices.Equal(ids, tt.want) {
				t.Fatalf("due=%v want=%v", ids, tt.want)
			}
		})
	}
}

func TestScanObjectVersionGroupsKeepsGroupsWhole(t *testing.T) {
	tests := []struct {
		name   string
		counts []int
		limit  int
	}{
		{name: "empty", counts: nil, limit: 2},
		{name: "single group larger than the limit", counts: []int{5}, limit: 2},
		{name: "mixed groups", counts: []int{1, 3, 2, 1, 4}, limit: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)

			want := map[string]int{}
			for i, n := range tt.counts {
				key := fmt.Sprintf("key-%02d", i)
				want[key] = n
				for v := 0; v < n; v++ {
					m := &storage.Metadatas{Key: key, VersionID: fmt.Sprintf("v%02d", v)}
					if err := storage.StoreObjectVersion("grp", m); err != nil {
						t.Fatalf("store version: %v", err)
					}
				}
			}

			got := map[string]int{}
			var cursor []byte
			for pages := 0; ; pages++ {
				if pages > len(tt.counts)+1 {
					t.Fatalf("scan did not terminate")
				}
				next, err := storage.ScanObjectVersionGroups("grp", cursor, tt.limit, func(versions []*storage.Metadatas) {
					if _, seen := got[versions[0].Key]; seen {
						t.Fatalf("group %s visited twice", versions[0].Key)
					}
					got[versions[0].Key] = len(versions)
				})
				if err != nil {
					t.Fatalf("scan: %v", err)
				}
				if next == nil {
					break
				}
				cursor = next
			}

			if len(got) != len(want) {
				t.Fatalf("groups=%v want=%v", got, want)
			}
			for k, n := range want {
				if got[k] != n {
					t.Fatalf("group %s size=%d want=%d", k, got[k], n)
				}
			}
		})
	}
}
