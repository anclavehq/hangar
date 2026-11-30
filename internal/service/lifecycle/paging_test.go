package lifecycle

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestScanExpiryCandidatesIsPaged(t *testing.T) {
	tests := []struct {
		name   string
		layout string
		limit  int
	}{
		{name: "empty bucket", layout: "", limit: 2},
		{name: "fits in one page", layout: "EFE", limit: 5},
		{name: "exact page boundary", layout: "EEEE", limit: 2},
		{name: "several pages with survivors", layout: "EFEEFEEFEE", limit: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			cfg := &bucket.LifecycleConfiguration{Rules: []bucket.LifecycleRule{{ID: "all", Enabled: true, ExpirationDays: 1}}}

			old := time.Now().Add(-48 * time.Hour).UnixMilli()
			var want []string
			for i, kind := range tt.layout {
				key := fmt.Sprintf("obj-%03d", i)
				createdAt := time.Now().UnixMilli()
				if kind == 'E' {
					createdAt = old
					want = append(want, key)
				}
				if err := storage.StoreMetadataInBucket("paged", &storage.Metadatas{Key: key, CreatedAt: createdAt}); err != nil {
					t.Fatalf("StoreMetadataInBucket: %v", err)
				}
			}

			var got []string
			var cursor []byte
			for pages := 0; ; pages++ {
				if pages > len(tt.layout)+1 {
					t.Fatalf("scan did not terminate")
				}
				keys, next, err := scanExpiryCandidates("paged", cfg, cursor, tt.limit)
				if err != nil {
					t.Fatalf("scanExpiryCandidates: %v", err)
				}
				if len(keys) > tt.limit {
					t.Fatalf("page holds %d candidates, limit %d", len(keys), tt.limit)
				}
				got = append(got, keys...)
				if next == nil {
					break
				}
				cursor = next
			}

			if !slices.Equal(got, want) {
				t.Fatalf("candidates=%v want=%v", got, want)
			}
		})
	}
}
