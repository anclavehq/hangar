package s3

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

const anonymousDropPolicy = `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::cpdst/*"}}`

func TestS3CopySourceAuthorization(t *testing.T) {
	tests := []struct {
		name       string
		srcPolicy  string
		dstPolicy  string
		srcPublic  bool
		request    func(t *testing.T, s *s3TestServer, scoped *auth.S3Key) *http.Response
		wantStatus int
	}{
		{
			name:      "anonymous copy from a private bucket into a writable bucket",
			dstPolicy: anonymousDropPolicy,
			request: func(t *testing.T, s *s3TestServer, _ *auth.S3Key) *http.Response {
				return anonymousCopy(t, s, "/cpdst/stolen.txt", "", "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:      "anonymous part copy from a private bucket",
			dstPolicy: anonymousDropPolicy,
			request: func(t *testing.T, s *s3TestServer, _ *auth.S3Key) *http.Response {
				uploadID := initiateUpload(t, s, "/cpdst/stolen.bin", nil)
				return anonymousCopy(t, s, "/cpdst/stolen.bin", "partNumber=1&uploadId="+uploadID, "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:      "anonymous copy from a public bucket",
			dstPolicy: anonymousDropPolicy,
			srcPublic: true,
			request: func(t *testing.T, s *s3TestServer, _ *auth.S3Key) *http.Response {
				return anonymousCopy(t, s, "/cpdst/copied.txt", "", "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusOK,
		},
		{
			name: "key scoped to the destination only",
			request: func(t *testing.T, s *s3TestServer, scoped *auth.S3Key) *http.Response {
				return keyCopy(t, s, scoped, "/cpdst/copied.txt", "", "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "key scoped to the destination only, part copy",
			request: func(t *testing.T, s *s3TestServer, scoped *auth.S3Key) *http.Response {
				uploadID := initiateUpload(t, s, "/cpdst/copied.bin", nil)
				return keyCopy(t, s, scoped, "/cpdst/copied.bin", "partNumber=1&uploadId="+uploadID, "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:      "key scoped to the destination with a policy granting read on the destination",
			dstPolicy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"SCOPED"},"Action":"s3:PutObject","Resource":"arn:aws:s3:::cpdst/*"}}`,
			request: func(t *testing.T, s *s3TestServer, scoped *auth.S3Key) *http.Response {
				return keyCopy(t, s, scoped, "/cpdst/copied.txt", "", "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:      "source policy grants read to a key scoped to the destination",
			srcPolicy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"SCOPED"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::cpsrc/*"}}`,
			request: func(t *testing.T, s *s3TestServer, scoped *auth.S3Key) *http.Response {
				return keyCopy(t, s, scoped, "/cpdst/copied.txt", "", "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusOK,
		},
		{
			name:      "source policy denies read to an admin key",
			srcPolicy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::cpsrc/*"}}`,
			request: func(t *testing.T, s *s3TestServer, _ *auth.S3Key) *http.Response {
				return keyCopy(t, s, s.key, "/cpdst/copied.txt", "", "/cpsrc/doc.txt")
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:      "source policy denies reading a version",
			srcPolicy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:GetObjectVersion","Resource":"arn:aws:s3:::cpsrc/*"}}`,
			request: func(t *testing.T, s *s3TestServer, _ *auth.S3Key) *http.Response {
				return keyCopy(t, s, s.key, "/cpdst/copied.txt", "", "/cpsrc/doc.txt?versionId=null")
			},
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			seedPolicyBucket(t, s, "cpsrc")
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cpdst"}); err != nil {
				t.Fatalf("create destination: %v", err)
			}

			scoped, err := auth.CreateS3Key([]string{auth.PermRead, auth.PermWrite}, []string{"cpdst"})
			if err != nil {
				t.Fatalf("create scoped key: %v", err)
			}

			if tc.srcPublic {
				if _, err := bucket.UpdatePublic("cpsrc", true); err != nil {
					t.Fatalf("make source public: %v", err)
				}
			}

			for name, doc := range map[string]string{"cpsrc": tc.srcPolicy, "cpdst": tc.dstPolicy} {
				if doc == "" {
					continue
				}
				doc = strings.ReplaceAll(doc, "SCOPED", scoped.AccessKeyID)
				if status, body := statusOf(t, s.putPolicy(t, name, doc)); status != http.StatusNoContent {
					t.Fatalf("put %s policy status=%d body=%s", name, status, body)
				}
			}

			if status, body := statusOf(t, tc.request(t, s, scoped)); status != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", status, tc.wantStatus, body)
			}
		})
	}
}

func anonymousCopy(t *testing.T, s *s3TestServer, path, query, source string) *http.Response {
	t.Helper()

	full := s.url + path
	if query != "" {
		full += "?" + query
	}
	req, err := http.NewRequest(http.MethodPut, full, bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("x-amz-copy-source", source)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("anonymous copy %s: %v", path, err)
	}
	return resp
}

func keyCopy(t *testing.T, s *s3TestServer, key *auth.S3Key, path, query, source string) *http.Response {
	t.Helper()

	previous := s.key
	s.key = key
	defer func() { s.key = previous }()

	req := s.sign(t, http.MethodPut, path, query, nil)
	req.Header.Set("x-amz-copy-source", source)

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("copy %s: %v", path, err)
	}
	return resp
}
