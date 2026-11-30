package auth

import (
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestPurgeBucketTokens(t *testing.T) {
	tests := []struct {
		name   string
		tokens []string
	}{
		{name: "no tokens", tokens: nil},
		{name: "stored tokens", tokens: []string{"token:abc", "token:def"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			db := database.LocalStore()

			for _, key := range tt.tokens {
				if err := db.Put([]byte(key), []byte(`{"bucket_name":"b"}`)); err != nil {
					t.Fatalf("seed %s: %v", key, err)
				}
			}
			key, err := CreateS3Key([]string{PermRead}, nil)
			if err != nil {
				t.Fatalf("CreateS3Key: %v", err)
			}

			purged, err := PurgeBucketTokens(db)
			if err != nil {
				t.Fatalf("PurgeBucketTokens: %v", err)
			}
			if purged != len(tt.tokens) {
				t.Fatalf("purged %d tokens, want %d", purged, len(tt.tokens))
			}

			for _, k := range tt.tokens {
				if exists, err := db.Exist([]byte(k)); err != nil || exists {
					t.Fatalf("%s still stored (err=%v)", k, err)
				}
			}
			if _, err := GetS3Key(key.AccessKeyID); err != nil {
				t.Fatalf("S3 key lost by the purge: %v", err)
			}
		})
	}
}
