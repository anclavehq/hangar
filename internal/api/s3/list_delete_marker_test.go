package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3ListHidesKeysWhoseLatestIsDeleteMarker(t *testing.T) {
	tests := []struct {
		name      string
		versioned bool
	}{
		{name: "versioned bucket", versioned: true},
		{name: "unversioned bucket", versioned: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "lbucket"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}
			if tc.versioned {
				if _, err := bucket.UpdateVersioning("lbucket", true); err != nil {
					t.Fatalf("versioning: %v", err)
				}
			}

			for _, key := range []string{"kept", "gone"} {
				resp := s.do(t, http.MethodPut, "/lbucket/"+key, "", []byte(key))
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("put %s: %d", key, resp.StatusCode)
				}
			}

			resp := s.do(t, http.MethodDelete, "/lbucket/gone", "", nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("delete: %d", resp.StatusCode)
			}

			resp = s.do(t, http.MethodGet, "/lbucket", "list-type=2", nil)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("list: %d body=%s", resp.StatusCode, body)
			}

			var listed ListBucketResultV2
			if err := xml.Unmarshal(body, &listed); err != nil {
				t.Fatalf("decode: %v", err)
			}
			keys := make([]string, 0, len(listed.Contents))
			for _, c := range listed.Contents {
				keys = append(keys, c.Key)
			}
			if !slices.Equal(keys, []string{"kept"}) {
				t.Fatalf("listed keys=%v want [kept]", keys)
			}
		})
	}
}
