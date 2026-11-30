package object

import (
	"bytes"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestDeleteObjectBucketLookup(t *testing.T) {
	tests := []struct {
		name          string
		prepareBucket func(t *testing.T)
		wantErr       bool
		wantCurrent   bool
	}{
		{
			name: "corrupt versioned bucket record fails without deleting",
			prepareBucket: func(t *testing.T) {
				if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "versioned"}); err != nil {
					t.Fatalf("CreateBucket: %v", err)
				}
				if _, err := bucket.UpdateVersioning("versioned", true); err != nil {
					t.Fatalf("UpdateVersioning: %v", err)
				}
				if err := database.LocalStore().Put([]byte("bucket:versioned"), []byte("{corrupt")); err != nil {
					t.Fatalf("corrupt bucket record: %v", err)
				}
			},
			wantErr:     true,
			wantCurrent: true,
		},
		{
			name:          "missing bucket record deletes like an unversioned bucket",
			prepareBucket: func(*testing.T) {},
			wantErr:       false,
			wantCurrent:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)

			if _, err := PutObject(&PutObjectRequest{Bucket: "versioned", Key: "obj", Body: bytes.NewReader([]byte("payload"))}); err != nil {
				t.Fatalf("PutObject: %v", err)
			}
			tt.prepareBucket(t)

			_, err := DeleteObject(&DeleteObjectRequest{Bucket: "versioned", Key: "obj"})
			if gotErr := err != nil; gotErr != tt.wantErr {
				t.Fatalf("DeleteObject err=%v, wantErr=%v", err, tt.wantErr)
			}

			current, err := storage.GetMetadataFromBucket("versioned", "obj")
			hasCurrent := err == nil && current != nil && !current.IsDeleteMarker
			if hasCurrent != tt.wantCurrent {
				t.Fatalf("current object present=%v (err=%v), want %v", hasCurrent, err, tt.wantCurrent)
			}
		})
	}
}
