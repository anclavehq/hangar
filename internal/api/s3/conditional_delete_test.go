package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3DeleteObjectIfMatch(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		ifMatch    func(etag string) string
		wantStatus int
		wantCode   string
		wantKept   bool
	}{
		{name: "matching etag", path: "/cdb/k", ifMatch: func(etag string) string { return etag }, wantStatus: http.StatusNoContent},
		{name: "wildcard on existing key", path: "/cdb/k", ifMatch: func(string) string { return "*" }, wantStatus: http.StatusNoContent},
		{name: "wrong etag", path: "/cdb/k", ifMatch: func(string) string { return `"deadbeef"` }, wantStatus: http.StatusPreconditionFailed, wantCode: "PreconditionFailed", wantKept: true},
		{name: "missing key", path: "/cdb/missing", ifMatch: func(string) string { return "*" }, wantStatus: http.StatusNotFound, wantCode: "NoSuchKey", wantKept: true},
		{name: "no header on missing key", path: "/cdb/missing", ifMatch: func(string) string { return "" }, wantStatus: http.StatusNoContent, wantKept: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cdb"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			resp := s.do(t, http.MethodPut, "/cdb/k", "", []byte("v1"))
			resp.Body.Close()
			etag := resp.Header.Get("ETag")

			req := s.sign(t, http.MethodDelete, tt.path, "", nil)
			if v := tt.ifMatch(etag); v != "" {
				req.Header.Set("If-Match", v)
			}

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("delete: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tt.wantStatus, body)
			}
			if tt.wantCode != "" && !strings.Contains(string(body), "<Code>"+tt.wantCode+"</Code>") {
				t.Fatalf("body=%s want code %s", body, tt.wantCode)
			}

			resp = s.do(t, http.MethodHead, "/cdb/k", "", nil)
			resp.Body.Close()
			if kept := resp.StatusCode == http.StatusOK; kept != tt.wantKept {
				t.Fatalf("object kept=%v want %v", kept, tt.wantKept)
			}
		})
	}
}

func TestS3DeleteObjectsETag(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cdm"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	etags := map[string]string{}
	for _, key := range []string{"match", "stale", "any", "plain"} {
		resp := s.do(t, http.MethodPut, "/cdm/"+key, "", []byte(key))
		resp.Body.Close()
		etags[key] = resp.Header.Get("ETag")
	}

	body, err := xml.Marshal(DeleteRequest{Objects: []DeleteRequestObject{
		{Key: "match", ETag: etags["match"]},
		{Key: "stale", ETag: `"deadbeef"`},
		{Key: "any", ETag: "*"},
		{Key: "missing", ETag: "*"},
		{Key: "plain"},
	}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	resp := s.do(t, http.MethodPost, "/cdm", "delete=", body)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}

	var result DeleteResult
	if err := xml.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode: %v", err)
	}

	errorCodes := map[string]string{}
	for _, e := range result.Errors {
		errorCodes[e.Key] = e.Code
	}
	deleted := map[string]bool{}
	for _, d := range result.Deleted {
		deleted[d.Key] = true
	}

	tests := []struct {
		key         string
		wantDeleted bool
		wantCode    string
		wantStatus  int
	}{
		{key: "match", wantDeleted: true, wantStatus: http.StatusNotFound},
		{key: "stale", wantCode: "PreconditionFailed", wantStatus: http.StatusOK},
		{key: "any", wantDeleted: true, wantStatus: http.StatusNotFound},
		{key: "missing", wantCode: "NoSuchKey", wantStatus: http.StatusNotFound},
		{key: "plain", wantDeleted: true, wantStatus: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			if deleted[tt.key] != tt.wantDeleted {
				t.Fatalf("deleted=%v want %v (result %s)", deleted[tt.key], tt.wantDeleted, raw)
			}
			if errorCodes[tt.key] != tt.wantCode {
				t.Fatalf("code=%q want %q", errorCodes[tt.key], tt.wantCode)
			}

			resp := s.do(t, http.MethodHead, "/cdm/"+tt.key, "", nil)
			resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("head status=%d want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}
