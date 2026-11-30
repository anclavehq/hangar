package s3

import (
	"encoding/xml"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func initiateUpload(t *testing.T, s *s3TestServer, path string, headers map[string]string) string {
	t.Helper()
	req := s.sign(t, http.MethodPost, path, "uploads=", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("initiate: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initiate status=%d", resp.StatusCode)
	}
	var out InitiateMultipartUploadResult
	if err := xml.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode initiate: %v", err)
	}
	return out.UploadID
}

func uploadPart(t *testing.T, s *s3TestServer, path, uploadID string, number int, body []byte) string {
	t.Helper()
	resp := s.do(t, http.MethodPut, path, "partNumber="+strconv.Itoa(number)+"&uploadId="+uploadID, body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload part status=%d", resp.StatusCode)
	}
	return resp.Header.Get("ETag")
}

func completeUpload(t *testing.T, s *s3TestServer, path, uploadID, etag string, headers map[string]string, wantStatus int) {
	t.Helper()
	body := []byte(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>` + etag + `</ETag></Part></CompleteMultipartUpload>`)
	resp := doWithHeaders(t, s, http.MethodPost, path, "uploadId="+uploadID, body, headers)
	if resp.StatusCode != wantStatus {
		t.Fatalf("complete status=%d want %d", resp.StatusCode, wantStatus)
	}
}

func TestS3ConditionalWritesOnCopyAndComplete(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cwc"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	resp := s.do(t, http.MethodPut, "/cwc/src", "", []byte("source"))
	resp.Body.Close()
	resp = s.do(t, http.MethodPut, "/cwc/existing", "", []byte("existing"))
	resp.Body.Close()
	existingETag := resp.Header.Get("ETag")

	t.Run("copy if-none-match on existing destination", func(t *testing.T) {
		r := doWithHeaders(t, s, http.MethodPut, "/cwc/existing", "", nil, map[string]string{"x-amz-copy-source": "/cwc/src", "If-None-Match": "*"})
		if r.StatusCode != http.StatusPreconditionFailed {
			t.Fatalf("status=%d want 412", r.StatusCode)
		}
	})

	t.Run("copy if-match on destination etag", func(t *testing.T) {
		r := doWithHeaders(t, s, http.MethodPut, "/cwc/existing", "", nil, map[string]string{"x-amz-copy-source": "/cwc/src", "If-Match": existingETag})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("status=%d want 200", r.StatusCode)
		}
	})

	t.Run("complete if-none-match on existing key", func(t *testing.T) {
		uploadID := initiateUpload(t, s, "/cwc/src", nil)
		etag := uploadPart(t, s, "/cwc/src", uploadID, 1, []byte("mp"))
		completeUpload(t, s, "/cwc/src", uploadID, etag, map[string]string{"If-None-Match": "*"}, http.StatusPreconditionFailed)
	})
}

func TestS3CopySourceDatesUseSecondResolution(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cpsec"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	resp := s.do(t, http.MethodPut, "/cpsec/src", "", []byte("v1"))
	resp.Body.Close()
	head := s.do(t, http.MethodHead, "/cpsec/src", "", nil)
	head.Body.Close()
	lastModified := head.Header.Get("Last-Modified")

	tests := []struct {
		name       string
		header     string
		wantStatus int
	}{
		{name: "unmodified since own last-modified", header: "x-amz-copy-source-if-unmodified-since", wantStatus: http.StatusOK},
		{name: "modified since own last-modified", header: "x-amz-copy-source-if-modified-since", wantStatus: http.StatusPreconditionFailed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := doWithHeaders(t, s, http.MethodPut, "/cpsec/dst", "", nil, map[string]string{"x-amz-copy-source": "/cpsec/src", tc.header: lastModified})
			if r.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d", r.StatusCode, tc.wantStatus)
			}
		})
	}
}

func TestS3RetentionChangeRules(t *testing.T) {
	near := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	far := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)

	tests := []struct {
		name        string
		mode        string
		retainUntil string
		newMode     string
		newUntil    string
		bypass      bool
		adminKey    bool
		wantStatus  int
	}{
		{name: "compliance shorten with admin bypass", mode: "COMPLIANCE", retainUntil: far, newMode: "COMPLIANCE", newUntil: near, bypass: true, adminKey: true, wantStatus: http.StatusForbidden},
		{name: "compliance downgrade", mode: "COMPLIANCE", retainUntil: far, newMode: "GOVERNANCE", newUntil: far, bypass: true, adminKey: true, wantStatus: http.StatusForbidden},
		{name: "compliance extend", mode: "COMPLIANCE", retainUntil: near, newMode: "COMPLIANCE", newUntil: far, wantStatus: http.StatusOK},
		{name: "expired compliance can change", mode: "COMPLIANCE", retainUntil: past, newMode: "GOVERNANCE", newUntil: near, wantStatus: http.StatusOK},
		{name: "governance shorten without bypass", mode: "GOVERNANCE", retainUntil: far, newMode: "GOVERNANCE", newUntil: near, adminKey: true, wantStatus: http.StatusForbidden},
		{name: "governance shorten bypass without admin", mode: "GOVERNANCE", retainUntil: far, newMode: "GOVERNANCE", newUntil: near, bypass: true, wantStatus: http.StatusForbidden},
		{name: "governance shorten bypass with admin", mode: "GOVERNANCE", retainUntil: far, newMode: "GOVERNANCE", newUntil: near, bypass: true, adminKey: true, wantStatus: http.StatusOK},
		{name: "governance extend", mode: "GOVERNANCE", retainUntil: near, newMode: "GOVERNANCE", newUntil: far, wantStatus: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			seedLockedBucket(t, "retrules")
			doWithHeaders(t, s, http.MethodPut, "/retrules/k", "", []byte("x"), map[string]string{hdrObjectLockMode: tc.mode, hdrObjectLockRetainUntilDate: tc.retainUntil})

			if !tc.adminKey {
				writer, err := auth.CreateS3Key([]string{auth.PermRead, auth.PermWrite}, nil)
				if err != nil {
					t.Fatalf("create writer key: %v", err)
				}
				s.key = writer
			}

			headers := map[string]string{}
			if tc.bypass {
				headers[hdrBypassGovernanceRetention] = "true"
			}
			body, _ := xml.Marshal(RetentionXML{Mode: tc.newMode, RetainUntilDate: tc.newUntil})
			resp := doWithHeaders(t, s, http.MethodPut, "/retrules/k", "retention=", body, headers)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}
}
