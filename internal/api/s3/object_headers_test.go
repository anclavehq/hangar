package s3

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func doWithHeaders(t *testing.T, s *s3TestServer, method, path, query string, body []byte, headers map[string]string) *http.Response {
	t.Helper()
	req := s.sign(t, method, path, query, body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

var storedObjectHeaders = map[string]string{
	"Content-Disposition": `attachment; filename="report.csv"`,
	"Content-Encoding":    "identity",
	"Content-Language":    "fr-FR",
	"Expires":             "Wed, 21 Oct 2037 07:28:00 GMT",
	"X-Amz-Meta-Owner":    "ops",
	"X-Amz-Meta-Project":  "hangar",
}

func assertStoredHeaders(t *testing.T, resp *http.Response) {
	t.Helper()
	for k, want := range storedObjectHeaders {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s=%q want %q", k, got, want)
		}
	}
}

func TestS3ObjectHeadersRoundTrip(t *testing.T) {
	writes := []struct {
		name  string
		write func(t *testing.T, s *s3TestServer, key string)
	}{
		{name: "put", write: func(t *testing.T, s *s3TestServer, key string) {
			resp := doWithHeaders(t, s, http.MethodPut, "/hdrs/"+key, "", []byte("body"), storedObjectHeaders)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", resp.StatusCode)
			}
		}},
		{name: "multipart", write: func(t *testing.T, s *s3TestServer, key string) {
			uploadID := initiateUpload(t, s, "/hdrs/"+key, storedObjectHeaders)
			etag := uploadPart(t, s, "/hdrs/"+key, uploadID, 1, []byte("body"))
			completeUpload(t, s, "/hdrs/"+key, uploadID, etag, nil, http.StatusOK)
		}},
		{name: "copy replace", write: func(t *testing.T, s *s3TestServer, key string) {
			resp := s.do(t, http.MethodPut, "/hdrs/plain-"+key, "", []byte("body"))
			resp.Body.Close()
			headers := map[string]string{"x-amz-copy-source": "/hdrs/plain-" + key, "x-amz-metadata-directive": "REPLACE"}
			for k, v := range storedObjectHeaders {
				headers[k] = v
			}
			if resp := doWithHeaders(t, s, http.MethodPut, "/hdrs/"+key, "", nil, headers); resp.StatusCode != http.StatusOK {
				t.Fatalf("copy: %d", resp.StatusCode)
			}
		}},
		{name: "copy default directive", write: func(t *testing.T, s *s3TestServer, key string) {
			doWithHeaders(t, s, http.MethodPut, "/hdrs/src-"+key, "", []byte("body"), storedObjectHeaders)
			headers := map[string]string{"x-amz-copy-source": "/hdrs/src-" + key, "X-Amz-Meta-Ignored": "yes"}
			if resp := doWithHeaders(t, s, http.MethodPut, "/hdrs/"+key, "", nil, headers); resp.StatusCode != http.StatusOK {
				t.Fatalf("copy: %d", resp.StatusCode)
			}
		}},
	}

	for _, w := range writes {
		t.Run(w.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "hdrs"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}
			w.write(t, s, "obj")

			for _, method := range []string{http.MethodGet, http.MethodHead} {
				resp := s.do(t, method, "/hdrs/obj", "", nil)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: %d", method, resp.StatusCode)
				}
				assertStoredHeaders(t, resp)
				if got := resp.Header.Get("X-Amz-Meta-Ignored"); got != "" {
					t.Errorf("COPY directive took request metadata: %q", got)
				}
			}
		})
	}
}

func TestS3ResponseOverridesBeatStoredHeaders(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ovr"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	doWithHeaders(t, s, http.MethodPut, "/ovr/k", "", []byte("x"), storedObjectHeaders)

	resp := s.do(t, http.MethodGet, "/ovr/k", "response-content-disposition=inline&response-content-language=en", nil)
	resp.Body.Close()
	if got := resp.Header.Get("Content-Disposition"); got != "inline" {
		t.Errorf("Content-Disposition=%q want inline", got)
	}
	if got := resp.Header.Get("Content-Language"); got != "en" {
		t.Errorf("Content-Language=%q want en", got)
	}
}

func TestS3CacheControlPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		public bool
		stored string
		query  string
		want   string
	}{
		{name: "public bucket default", public: true, want: "public, max-age=3600"},
		{name: "public bucket stored value", public: true, stored: "max-age=60, immutable", want: "max-age=60, immutable"},
		{name: "private bucket ignores stored value", stored: "public, max-age=86400", want: "private, no-store"},
		{name: "response override wins", stored: "max-age=60", query: "response-cache-control=no-cache", want: "no-cache"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ccbucket", Public: tc.public}); err != nil {
				t.Fatalf("bucket: %v", err)
			}
			headers := map[string]string{}
			if tc.stored != "" {
				headers["Cache-Control"] = tc.stored
			}
			doWithHeaders(t, s, http.MethodPut, "/ccbucket/k", "", []byte("x"), headers)

			resp := s.do(t, http.MethodGet, "/ccbucket/k", tc.query, nil)
			resp.Body.Close()
			if got := resp.Header.Get("Cache-Control"); got != tc.want {
				t.Fatalf("Cache-Control=%q want %q", got, tc.want)
			}
		})
	}
}

func TestS3UserMetadataLimit(t *testing.T) {
	tests := []struct {
		name       string
		valueBytes int
		wantStatus int
	}{
		{name: "at limit", valueBytes: maxUserMetadataBytes - len("big"), wantStatus: http.StatusOK},
		{name: "over limit", valueBytes: maxUserMetadataBytes - len("big") + 1, wantStatus: http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "metalim"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			headers := map[string]string{"X-Amz-Meta-Big": strings.Repeat("a", tc.valueBytes)}
			putResp := doWithHeaders(t, s, http.MethodPut, "/metalim/k", "", []byte("x"), headers)
			if putResp.StatusCode != tc.wantStatus {
				t.Fatalf("put: %d want %d", putResp.StatusCode, tc.wantStatus)
			}

			req := s.sign(t, http.MethodPost, "/metalim/mp", "uploads=", nil)
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("initiate: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("initiate: %d want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}
}

func TestS3MultipartInitiateKeepsTaggingAndLock(t *testing.T) {
	s := newS3TestServer(t)
	seedLockedBucket(t, "mpinit")

	retain := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	uploadID := initiateUpload(t, s, "/mpinit/k", map[string]string{
		"x-amz-tagging":              "team=infra",
		hdrObjectLockMode:            "COMPLIANCE",
		hdrObjectLockRetainUntilDate: retain.Format(time.RFC3339),
		hdrObjectLockLegalHold:       "ON",
		"x-amz-checksum-algorithm":   "SHA256",
	})
	etag := uploadPart(t, s, "/mpinit/k", uploadID, 1, []byte("payload"))
	completeUpload(t, s, "/mpinit/k", uploadID, etag, nil, http.StatusOK)

	resp := s.do(t, http.MethodHead, "/mpinit/k", "", nil)
	resp.Body.Close()
	if got := resp.Header.Get(hdrObjectLockMode); got != "COMPLIANCE" {
		t.Errorf("lock mode=%q want COMPLIANCE", got)
	}
	if got := resp.Header.Get(hdrObjectLockRetainUntilDate); got != retain.Format(time.RFC3339) {
		t.Errorf("retain until=%q want %q", got, retain.Format(time.RFC3339))
	}
	if got := resp.Header.Get(hdrObjectLockLegalHold); got != "ON" {
		t.Errorf("legal hold=%q want ON", got)
	}
	if got := resp.Header.Get("x-amz-tagging-count"); got != "1" {
		t.Errorf("tagging count=%q want 1", got)
	}
}

func TestS3StoredContentEncodingDropsAwsChunked(t *testing.T) {
	tests := []struct {
		name    string
		encoded string
		want    string
	}{
		{name: "aws-chunked only", encoded: "aws-chunked", want: ""},
		{name: "aws-chunked then br", encoded: "aws-chunked,br", want: "br"},
		{name: "br then aws-chunked with spaces", encoded: "br, aws-chunked", want: "br"},
		{name: "uppercase token", encoded: "AWS-CHUNKED", want: ""},
		{name: "unrelated encodings kept", encoded: "br,compress", want: "br,compress"},
	}

	writes := []struct {
		name  string
		write func(t *testing.T, s *s3TestServer, key string, headers map[string]string)
	}{
		{name: "put", write: func(t *testing.T, s *s3TestServer, key string, headers map[string]string) {
			if resp := doWithHeaders(t, s, http.MethodPut, "/enc/"+key, "", []byte("body"), headers); resp.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", resp.StatusCode)
			}
		}},
		{name: "multipart", write: func(t *testing.T, s *s3TestServer, key string, headers map[string]string) {
			uploadID := initiateUpload(t, s, "/enc/"+key, headers)
			etag := uploadPart(t, s, "/enc/"+key, uploadID, 1, []byte("body"))
			completeUpload(t, s, "/enc/"+key, uploadID, etag, nil, http.StatusOK)
		}},
	}

	for _, w := range writes {
		t.Run(w.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "enc"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			for i, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					key := "obj" + string(rune('a'+i))
					w.write(t, s, key, map[string]string{"Content-Encoding": tc.encoded})

					for _, method := range []string{http.MethodGet, http.MethodHead} {
						resp := s.do(t, method, "/enc/"+key, "", nil)
						resp.Body.Close()
						if resp.StatusCode != http.StatusOK {
							t.Fatalf("%s: %d", method, resp.StatusCode)
						}
						if got := resp.Header.Get("Content-Encoding"); got != tc.want {
							t.Errorf("%s Content-Encoding=%q want %q", method, got, tc.want)
						}
					}
				})
			}
		})
	}
}
