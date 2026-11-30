package s3

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/anclavehq/hangar/internal/service/audit"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func enableAuditLog(t *testing.T) {
	t.Helper()

	if err := audit.Init(audit.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "audit.jsonl")}); err != nil {
		t.Fatalf("audit init: %v", err)
	}
	t.Cleanup(func() { _ = audit.Close() })
}

func TestS3BucketChangesAreAudited(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		query      string
		body       []byte
		wantAction string
		wantResult string
	}{
		{name: "create bucket", method: http.MethodPut, path: "/audnew", wantAction: "s3.bucket.create", wantResult: audit.ResultSuccess},
		{name: "put versioning", method: http.MethodPut, path: "/audbkt", query: "versioning=", body: []byte(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`), wantAction: "s3.bucket.versioning.put", wantResult: audit.ResultSuccess},
		{name: "delete cors", method: http.MethodDelete, path: "/audbkt", query: "cors=", wantAction: "s3.bucket.cors.delete", wantResult: audit.ResultSuccess},
		{name: "malformed policy", method: http.MethodPut, path: "/audbkt", query: "policy=", body: []byte(`{}`), wantAction: "s3.bucket.policy.put", wantResult: audit.ResultError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableAuditLog(t)

			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "audbkt"}); err != nil {
				t.Fatalf("seed bucket: %v", err)
			}

			resp := s.do(t, tc.method, tc.path, tc.query, tc.body)
			resp.Body.Close()

			events, err := audit.Tail(10)
			if err != nil {
				t.Fatalf("audit tail: %v", err)
			}
			if len(events) == 0 {
				t.Fatal("no audit event recorded")
			}

			last := events[len(events)-1]
			if last.Action != tc.wantAction || last.Result != tc.wantResult || last.Actor != s.key.AccessKeyID {
				t.Fatalf("event=%+v want action %s result %s actor %s", last, tc.wantAction, tc.wantResult, s.key.AccessKeyID)
			}
		})
	}
}

func TestS3ObjectWritesAreNotAudited(t *testing.T) {
	s := newS3TestServer(t)
	enableAuditLog(t)

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "audobj"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	resp := s.do(t, http.MethodPut, "/audobj/key.txt", "", []byte("data"))
	resp.Body.Close()

	events, err := audit.Tail(10)
	if err != nil {
		t.Fatalf("audit tail: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("object write produced audit events: %+v", events)
	}
}
