package s3

import (
	"io"
	"net/http"
	"testing"

	"github.com/sowahq/hangar/internal/service/bucket"
)

func TestS3UnsupportedBucketSubresources(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "subres"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	tests := []struct {
		name       string
		method     string
		query      string
		body       []byte
		wantStatus int
		wantCode   string
	}{
		{"delete publicAccessBlock", http.MethodDelete, "publicAccessBlock=", nil, http.StatusNoContent, ""},
		{"delete ownershipControls", http.MethodDelete, "ownershipControls=", nil, http.StatusNoContent, ""},
		{"delete replication", http.MethodDelete, "replication=", nil, http.StatusNoContent, ""},
		{"delete analytics", http.MethodDelete, "analytics=&id=a1", nil, http.StatusNotFound, "NoSuchConfiguration"},
		{"delete versioning", http.MethodDelete, "versioning=", nil, http.StatusMethodNotAllowed, "MethodNotAllowed"},
		{"delete acl", http.MethodDelete, "acl=", nil, http.StatusMethodNotAllowed, "MethodNotAllowed"},
		{"delete object-lock", http.MethodDelete, "object-lock=", nil, http.StatusMethodNotAllowed, "MethodNotAllowed"},
		{"delete uploads", http.MethodDelete, "uploads=", nil, http.StatusMethodNotAllowed, "MethodNotAllowed"},
		{"get publicAccessBlock", http.MethodGet, "publicAccessBlock=", nil, http.StatusNotFound, "NoSuchPublicAccessBlockConfiguration"},
		{"get ownershipControls", http.MethodGet, "ownershipControls=", nil, http.StatusNotFound, "OwnershipControlsNotFoundError"},
		{"get replication", http.MethodGet, "replication=", nil, http.StatusNotFound, "ReplicationConfigurationNotFoundError"},
		{"get policyStatus", http.MethodGet, "policyStatus=", nil, http.StatusNotFound, "NoSuchBucketPolicy"},
		{"get analytics by id", http.MethodGet, "analytics=&id=a1", nil, http.StatusNotFound, "NoSuchConfiguration"},
		{"list analytics", http.MethodGet, "analytics=", nil, http.StatusOK, ""},
		{"list inventory", http.MethodGet, "inventory=", nil, http.StatusOK, ""},
		{"get accelerate", http.MethodGet, "accelerate=", nil, http.StatusOK, ""},
		{"get metadataTable", http.MethodGet, "metadataTable=", nil, http.StatusNotImplemented, "NotImplemented"},
		{"put publicAccessBlock", http.MethodPut, "publicAccessBlock=", []byte("<PublicAccessBlockConfiguration/>"), http.StatusNotImplemented, "NotImplemented"},
		{"put ownershipControls", http.MethodPut, "ownershipControls=", []byte("<OwnershipControls/>"), http.StatusNotImplemented, "NotImplemented"},
		{"put accelerate", http.MethodPut, "accelerate=", []byte("<AccelerateConfiguration/>"), http.StatusNotImplemented, "NotImplemented"},
		{"put location", http.MethodPut, "location=", nil, http.StatusMethodNotAllowed, "MethodNotAllowed"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := s.do(t, tc.method, "/subres", tc.query, tc.body)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantCode != "" && errorCode(t, body) != tc.wantCode {
				t.Fatalf("code=%q want %q", errorCode(t, body), tc.wantCode)
			}

			if _, err := bucket.GetBucket("subres"); err != nil {
				t.Fatalf("bucket gone after %s ?%s: %v", tc.method, tc.query, err)
			}
		})
	}
}

func TestS3GetBucketSubresourceDoesNotList(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "nolist"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	resp := s.do(t, http.MethodPut, "/nolist/secret.txt", "", []byte("x"))
	resp.Body.Close()

	resp = s.do(t, http.MethodGet, "/nolist", "publicAccessBlock=", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode == http.StatusOK || errorCode(t, body) != "NoSuchPublicAccessBlockConfiguration" {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestS3DeleteBucketIgnoresNonSubresourceQuery(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "xidbucket"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	resp := s.do(t, http.MethodDelete, "/xidbucket", "x-id=DeleteBucket", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status=%d want 204", resp.StatusCode)
	}

	if _, err := bucket.GetBucket("xidbucket"); err == nil {
		t.Fatal("bucket still exists after DeleteBucket")
	}
}

func TestS3UnsupportedBucketSubresourceRequiresPermission(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "subperm"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	resp, err := s.client.Get(s.url + "/subperm?publicAccessBlock")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("anonymous status=%d want 403", resp.StatusCode)
	}
}
