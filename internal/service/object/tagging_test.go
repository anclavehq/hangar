package object

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestTaggingDoesNotRevertConcurrentWrite(t *testing.T) {
	tags := []storage.Tag{{Key: "team", Value: "storage"}}

	updates := []struct {
		name   string
		update func(bucketName, key string) error
	}{
		{name: "put tagging", update: func(bucketName, key string) error {
			return PutObjectTagging(bucketName, key, "", tags)
		}},
		{name: "delete tagging", update: func(bucketName, key string) error {
			return DeleteObjectTagging(bucketName, key, "")
		}},
	}

	const (
		rounds  = 100
		taggers = 4
	)

	for _, u := range updates {
		t.Run(u.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "tagrace")
			putBody(t, "tagrace", "k", "initial")

			for i := range rounds {
				body := fmt.Sprintf("body-%d", i)

				putDone := make(chan struct{})
				var wg sync.WaitGroup
				var putRes *PutObjectResponse
				var putErr error
				tagErrs := make([]error, taggers)
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer close(putDone)
					putRes, putErr = PutObject(&PutObjectRequest{Bucket: "tagrace", Key: "k", Body: bytes.NewReader([]byte(body)), ContentType: "text/plain"})
				}()
				for n := range taggers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for {
							select {
							case <-putDone:
								return
							default:
							}
							if tagErrs[n] = u.update("tagrace", "k"); tagErrs[n] != nil {
								return
							}
						}
					}()
				}
				wg.Wait()

				if putErr != nil {
					t.Fatalf("round %d PutObject: %v", i, putErr)
				}
				if err := errors.Join(tagErrs...); err != nil {
					t.Fatalf("round %d tagging update: %v", i, err)
				}

				current, err := storage.GetMetadataFromBucket("tagrace", "k")
				if err != nil {
					t.Fatalf("round %d load current: %v", i, err)
				}
				if current.ETag != putRes.ETag {
					t.Fatalf("round %d: current etag %s, want %s from the concurrent PUT", i, current.ETag, putRes.ETag)
				}
			}
		})
	}
}

func TestVersionedTaggingKeepsCurrentAndVersionInSync(t *testing.T) {
	tags := []storage.Tag{{Key: "env", Value: "prod"}}

	tests := []struct {
		name      string
		versionID func(res *PutObjectResponse) string
	}{
		{name: "current", versionID: func(*PutObjectResponse) string { return "" }},
		{name: "explicit version", versionID: func(res *PutObjectResponse) string { return res.VersionID }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			enableVersioning(t, "tagsync")
			res := putBody(t, "tagsync", "k", "v1")

			if err := PutObjectTagging("tagsync", "k", tc.versionID(res), tags); err != nil {
				t.Fatalf("PutObjectTagging: %v", err)
			}

			current, err := GetObjectTagging("tagsync", "k", "")
			if err != nil {
				t.Fatalf("GetObjectTagging current: %v", err)
			}
			version, err := GetObjectTagging("tagsync", "k", res.VersionID)
			if err != nil {
				t.Fatalf("GetObjectTagging version: %v", err)
			}
			if !reflect.DeepEqual(current, tags) || !reflect.DeepEqual(version, tags) {
				t.Fatalf("current=%v version=%v want both %v", current, version, tags)
			}
		})
	}
}
