package bucket

import (
	"errors"
	"sync"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func runConcurrently(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn()
		}()
	}
	close(start)
	wg.Wait()
}

func TestConcurrentBucketUpdatesKeepEveryField(t *testing.T) {
	tests := []struct {
		name   string
		rounds int
	}{
		{name: "quota versioning and public", rounds: 200},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)

			if _, err := CreateBucket(&CreateBucketRequest{Name: "racy"}); err != nil {
				t.Fatalf("CreateBucket: %v", err)
			}

			for round := 1; round <= tt.rounds; round++ {
				wantBytes := int64(round)
				wantVersioning := round%2 == 0
				wantPublic := round%3 == 0

				runConcurrently(
					func() {
						if _, err := UpdateQuota("racy", wantBytes, 0); err != nil {
							t.Errorf("UpdateQuota: %v", err)
						}
					},
					func() {
						if _, err := UpdateVersioning("racy", wantVersioning); err != nil {
							t.Errorf("UpdateVersioning: %v", err)
						}
					},
					func() {
						if _, err := UpdatePublic("racy", wantPublic); err != nil {
							t.Errorf("UpdatePublic: %v", err)
						}
					},
				)

				got, err := GetBucket("racy")
				if err != nil {
					t.Fatalf("GetBucket: %v", err)
				}
				if got.MaxBytes != wantBytes || got.VersioningEnabled != wantVersioning || got.Public != wantPublic {
					t.Fatalf("round %d: got max_bytes=%d versioning=%v public=%v, want %d/%v/%v",
						round, got.MaxBytes, got.VersioningEnabled, got.Public, wantBytes, wantVersioning, wantPublic)
				}
			}
		})
	}
}

func TestConcurrentCreateBucketHasSingleWinner(t *testing.T) {
	tests := []struct {
		name     string
		creators int
	}{
		{name: "two creators", creators: 2},
		{name: "eight creators", creators: 8},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)

			for round := range 50 {
				name := "dup-" + string(rune('a'+round%26)) + string(rune('a'+round/26))

				var mu sync.Mutex
				created := 0
				fns := make([]func(), tt.creators)
				for i := range fns {
					fns[i] = func() {
						_, err := CreateBucket(&CreateBucketRequest{Name: name})
						if err != nil && !errors.Is(err, ErrBucketExists) {
							t.Errorf("CreateBucket: %v", err)
							return
						}
						if err == nil {
							mu.Lock()
							created++
							mu.Unlock()
						}
					}
				}
				runConcurrently(fns...)

				if created != 1 {
					t.Fatalf("bucket %s: %d creators succeeded, want exactly 1", name, created)
				}
			}
		})
	}
}

func TestDeleteBucketRacingConfigWriteLeavesNoOrphan(t *testing.T) {
	tests := []struct {
		name  string
		put   func(name string) error
		probe []byte
	}{
		{
			name:  "lifecycle",
			put:   func(name string) error { return PutLifecycle(name, validLifecycleForTest()) },
			probe: lifecycleKey("orphan"),
		},
		{
			name:  "cors",
			put:   func(name string) error { return PutCORS(name, &CORSConfiguration{}) },
			probe: corsKey("orphan"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			db := database.LocalStore()

			for round := range 300 {
				if _, err := CreateBucket(&CreateBucketRequest{Name: "orphan"}); err != nil {
					t.Fatalf("round %d CreateBucket: %v", round, err)
				}

				runConcurrently(
					func() { _ = tt.put("orphan") },
					func() {
						if err := DeleteBucket(&DeleteBucketRequest{Name: "orphan", Force: true}); err != nil {
							t.Errorf("DeleteBucket: %v", err)
						}
					},
				)

				orphaned, err := db.Exist(tt.probe)
				if err != nil {
					t.Fatalf("Exist: %v", err)
				}
				if orphaned {
					t.Fatalf("round %d: %s configuration survived DeleteBucket", round, tt.name)
				}
			}
		})
	}
}

func TestDeleteBucketRemovesEveryConfiguration(t *testing.T) {
	tests := []struct {
		name string
		put  func() error
		key  []byte
	}{
		{name: "lifecycle", put: func() error { return PutLifecycle("cfg", validLifecycleForTest()) }, key: lifecycleKey("cfg")},
		{name: "cors", put: func() error { return PutCORS("cfg", &CORSConfiguration{}) }, key: corsKey("cfg")},
		{name: "encryption", put: func() error { return PutEncryption("cfg", &EncryptionConfig{Algorithm: "AES256"}) }, key: encryptionKey("cfg")},
		{name: "tagging", put: func() error { return PutBucketTagging("cfg", []Tag{{Key: "k", Value: "v"}}) }, key: taggingKey("cfg")},
		{name: "website", put: func() error { return PutWebsite("cfg", &WebsiteConfig{IndexDocument: "index.html"}) }, key: websiteKey("cfg")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)

			if _, err := CreateBucket(&CreateBucketRequest{Name: "cfg"}); err != nil {
				t.Fatalf("CreateBucket: %v", err)
			}
			if err := tt.put(); err != nil {
				t.Fatalf("put %s: %v", tt.name, err)
			}
			if err := DeleteBucket(&DeleteBucketRequest{Name: "cfg"}); err != nil {
				t.Fatalf("DeleteBucket: %v", err)
			}

			exists, err := database.LocalStore().Exist(tt.key)
			if err != nil {
				t.Fatalf("Exist: %v", err)
			}
			if exists {
				t.Fatalf("%s configuration survived DeleteBucket", tt.name)
			}
			if _, err := GetBucket("cfg"); !errors.Is(err, ErrBucketNotFound) {
				t.Fatalf("GetBucket after delete: err=%v, want ErrBucketNotFound", err)
			}
		})
	}
}

func validLifecycleForTest() *LifecycleConfiguration {
	return &LifecycleConfiguration{Rules: []LifecycleRule{{Enabled: true, ExpirationDays: 1}}}
}
