package bucket

import (
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestBucketLoggingCRUD(t *testing.T) {
	testutil.SetupServer(t)
	if _, err := CreateBucket(&CreateBucketRequest{Name: "logsrc"}); err != nil {
		t.Fatalf("src: %v", err)
	}
	if _, err := CreateBucket(&CreateBucketRequest{Name: "logtgt"}); err != nil {
		t.Fatalf("tgt: %v", err)
	}

	if _, err := GetLogging("logsrc"); err == nil {
		t.Fatalf("expected not found before put")
	}

	if err := PutLogging("logsrc", &LoggingConfig{TargetBucket: "logtgt", TargetPrefix: "logs/"}); err != nil {
		t.Fatalf("put: %v", err)
	}

	cfg, err := GetLogging("logsrc")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if cfg.TargetBucket != "logtgt" || cfg.TargetPrefix != "logs/" {
		t.Fatalf("got %+v", cfg)
	}

	if err := PutLogging("logsrc", &LoggingConfig{TargetBucket: "nonexistent"}); err == nil {
		t.Fatalf("expected error on missing target")
	}

	if err := DeleteLogging("logsrc"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := GetLogging("logsrc"); err == nil {
		t.Fatalf("expected not found after delete")
	}
}

func ageLoggingCacheEntry(t *testing.T, bucket string, age time.Duration) {
	t.Helper()

	loggingCacheMu.Lock()
	defer loggingCacheMu.Unlock()

	entry, ok := loggingCache[bucket]
	if !ok {
		t.Fatalf("no cache entry for %s", bucket)
	}
	entry.loadedAt = time.Now().Add(-age)
	loggingCache[bucket] = entry
}

func TestCachedLoggingCachesFailuresBriefly(t *testing.T) {
	tests := []struct {
		name    string
		age     time.Duration
		wantErr bool
	}{
		{name: "fresh failure is served from cache", age: 0, wantErr: true},
		{name: "expired failure reloads", age: loggingFailureCacheTTL, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			invalidateLoggingCache("cachesrc")
			t.Cleanup(func() { invalidateLoggingCache("cachesrc") })

			db := database.LocalStore()
			if err := db.Put(loggingKey("cachesrc"), []byte("{broken")); err != nil {
				t.Fatalf("seed corrupt config: %v", err)
			}
			if _, err := CachedLogging("cachesrc"); err == nil {
				t.Fatal("expected error for corrupt config")
			}

			if err := db.Put(loggingKey("cachesrc"), []byte(`{"target_bucket":"tgt"}`)); err != nil {
				t.Fatalf("repair config: %v", err)
			}
			ageLoggingCacheEntry(t, "cachesrc", tt.age)

			cfg, err := CachedLogging("cachesrc")
			if gotErr := err != nil; gotErr != tt.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tt.wantErr)
			}
			if !tt.wantErr && (cfg == nil || cfg.TargetBucket != "tgt") {
				t.Fatalf("cfg=%+v want target tgt", cfg)
			}
		})
	}
}

func TestCachedLoggingKeepsSuccessLongerThanFailure(t *testing.T) {
	testutil.SetupServer(t)
	invalidateLoggingCache("oksrc")
	t.Cleanup(func() { invalidateLoggingCache("oksrc") })

	db := database.LocalStore()
	if err := db.Put(loggingKey("oksrc"), []byte(`{"target_bucket":"first"}`)); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if _, err := CachedLogging("oksrc"); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if err := db.Put(loggingKey("oksrc"), []byte(`{"target_bucket":"second"}`)); err != nil {
		t.Fatalf("overwrite config: %v", err)
	}
	ageLoggingCacheEntry(t, "oksrc", loggingFailureCacheTTL)

	cfg, err := CachedLogging("oksrc")
	if err != nil {
		t.Fatalf("cached: %v", err)
	}
	if cfg.TargetBucket != "first" {
		t.Fatalf("target=%q want cached first", cfg.TargetBucket)
	}
}
