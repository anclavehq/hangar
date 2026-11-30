package s3

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
)

const (
	hdrKMSKeyID     = "x-amz-server-side-encryption-aws-kms-key-id"
	hdrKMSContext   = "x-amz-server-side-encryption-context"
	hdrKMSBucketKey = "x-amz-server-side-encryption-bucket-key-enabled"
)

type kmsEcho struct {
	keyID     string
	context   string
	bucketKey string
}

func seedKMSBucket(t *testing.T, name string, keyIDs ...string) {
	t.Helper()
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	for _, id := range keyIDs {
		if _, err := sse.CreateKMSKey(id, ""); err != nil {
			t.Fatalf("create kms key %s: %v", id, err)
		}
	}
}

func (s *s3TestServer) doWithHeaders(t *testing.T, method, path, query string, body []byte, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req := s.sign(t, method, path, query, body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp, raw
}

func assertKMSEcho(t *testing.T, step string, resp *http.Response, want kmsEcho) {
	t.Helper()
	if got := resp.Header.Get("x-amz-server-side-encryption"); got != "aws:kms" {
		t.Fatalf("%s: algorithm echo=%q want aws:kms", step, got)
	}
	if got := resp.Header.Get(hdrKMSKeyID); got != want.keyID {
		t.Fatalf("%s: key id echo=%q want %q", step, got, want.keyID)
	}
	if got := resp.Header.Get(hdrKMSContext); got != want.context {
		t.Fatalf("%s: context echo=%q want %q", step, got, want.context)
	}
	if got := resp.Header.Get(hdrKMSBucketKey); got != want.bucketKey {
		t.Fatalf("%s: bucket key echo=%q want %q", step, got, want.bucketKey)
	}
}

func TestS3SSEKMSPutGetHead(t *testing.T) {
	encryptionContext := base64.StdEncoding.EncodeToString([]byte(`{"department":"finance"}`))

	tests := []struct {
		name    string
		headers map[string]string
		want    kmsEcho
	}{
		{name: "default key", headers: map[string]string{}, want: kmsEcho{keyID: sse.DefaultKMSKeyID}},
		{name: "bare key id", headers: map[string]string{hdrKMSKeyID: "app"}, want: kmsEcho{keyID: "app"}},
		{name: "key arn", headers: map[string]string{hdrKMSKeyID: "arn:aws:kms:us-east-1:111122223333:key/app"}, want: kmsEcho{keyID: "app"}},
		{name: "alias", headers: map[string]string{hdrKMSKeyID: "alias/app"}, want: kmsEcho{keyID: "app"}},
		{
			name:    "context and bucket key",
			headers: map[string]string{hdrKMSKeyID: "app", hdrKMSContext: encryptionContext, hdrKMSBucketKey: "true"},
			want:    kmsEcho{keyID: "app", context: encryptionContext, bucketKey: "true"},
		},
		{name: "bucket key disabled", headers: map[string]string{hdrKMSKeyID: "app", hdrKMSBucketKey: "false"}, want: kmsEcho{keyID: "app"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableMasterKey(t)
			seedKMSBucket(t, "kms", "app")

			headers := map[string]string{"x-amz-server-side-encryption": "aws:kms"}
			for k, v := range tt.headers {
				headers[k] = v
			}

			payload := bytes.Repeat([]byte("K"), 2*1024+77)
			resp, raw := s.doWithHeaders(t, http.MethodPut, "/kms/obj", "", payload, headers)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("put status=%d body=%s", resp.StatusCode, raw)
			}
			assertKMSEcho(t, "put", resp, tt.want)

			resp, raw = s.doWithHeaders(t, http.MethodGet, "/kms/obj", "", nil, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("get status=%d body=%s", resp.StatusCode, raw)
			}
			if !bytes.Equal(raw, payload) {
				t.Fatal("get payload mismatch")
			}
			assertKMSEcho(t, "get", resp, tt.want)

			resp, _ = s.doWithHeaders(t, http.MethodHead, "/kms/obj", "", nil, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("head status=%d", resp.StatusCode)
			}
			assertKMSEcho(t, "head", resp, tt.want)
		})
	}
}

func TestS3SSEKMSRequestErrors(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		noMaster   bool
		wantStatus int
		wantCode   string
	}{
		{name: "unknown key", headers: map[string]string{hdrKMSKeyID: "missing"}, wantStatus: http.StatusBadRequest, wantCode: "KMS.NotFoundException"},
		{name: "disabled key", headers: map[string]string{hdrKMSKeyID: "off"}, wantStatus: http.StatusBadRequest, wantCode: "KMS.DisabledException"},
		{name: "invalid key id", headers: map[string]string{hdrKMSKeyID: "bad key"}, wantStatus: http.StatusBadRequest, wantCode: "InvalidArgument"},
		{name: "context not base64", headers: map[string]string{hdrKMSContext: "%%%"}, wantStatus: http.StatusBadRequest, wantCode: "InvalidArgument"},
		{name: "context not json", headers: map[string]string{hdrKMSContext: base64.StdEncoding.EncodeToString([]byte("nope"))}, wantStatus: http.StatusBadRequest, wantCode: "InvalidArgument"},
		{name: "invalid bucket key value", headers: map[string]string{hdrKMSBucketKey: "maybe"}, wantStatus: http.StatusBadRequest, wantCode: "InvalidArgument"},
		{name: "master key missing", noMaster: true, headers: map[string]string{}, wantStatus: http.StatusServiceUnavailable},
		{
			name:       "kms key id with AES256",
			headers:    map[string]string{"x-amz-server-side-encryption": "AES256", hdrKMSKeyID: "app"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidArgument",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableMasterKey(t)
			seedKMSBucket(t, "kmserr", "app", "off")
			if _, err := sse.DisableKMSKey("off"); err != nil {
				t.Fatalf("disable: %v", err)
			}
			if tt.noMaster {
				config.SetMasterKeyForTest(nil)
			}

			headers := map[string]string{"x-amz-server-side-encryption": "aws:kms"}
			for k, v := range tt.headers {
				headers[k] = v
			}

			resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmserr/obj", "", []byte("payload"), headers)
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tt.wantStatus, raw)
			}
			if tt.wantCode != "" && !strings.Contains(string(raw), "<Code>"+tt.wantCode+"</Code>") {
				t.Fatalf("body=%s want code %s", raw, tt.wantCode)
			}
		})
	}
}

func TestS3SSEKMSDisabledKeyRead(t *testing.T) {
	s := newS3TestServer(t)
	enableMasterKey(t)
	seedKMSBucket(t, "kmsread", "app")

	resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmsread/obj", "", []byte("secret"), map[string]string{
		"x-amz-server-side-encryption": "aws:kms",
		hdrKMSKeyID:                    "app",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d body=%s", resp.StatusCode, raw)
	}

	if _, err := sse.DisableKMSKey("app"); err != nil {
		t.Fatalf("disable: %v", err)
	}

	resp, raw = s.doWithHeaders(t, http.MethodGet, "/kmsread/obj", "", nil, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "<Code>KMS.DisabledException</Code>") {
		t.Fatalf("get status=%d body=%s want KMS.DisabledException", resp.StatusCode, raw)
	}
}

func TestS3SSEKMSMultipart(t *testing.T) {
	s := newS3TestServer(t)
	enableMasterKey(t)
	seedKMSBucket(t, "kmsmpu", "mpu")

	want := kmsEcho{keyID: "mpu", bucketKey: "true"}
	resp, raw := s.doWithHeaders(t, http.MethodPost, "/kmsmpu/big", "uploads=", nil, map[string]string{
		"x-amz-server-side-encryption": "aws:kms",
		hdrKMSKeyID:                    "mpu",
		hdrKMSBucketKey:                "true",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initiate status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "initiate", resp, want)

	var init InitiateMultipartUploadResult
	if err := xml.Unmarshal(raw, &init); err != nil {
		t.Fatalf("decode initiate: %v", err)
	}

	payload := bytes.Repeat([]byte("M"), 3*1024+5)
	resp, raw = s.doWithHeaders(t, http.MethodPut, "/kmsmpu/big", "partNumber=1&uploadId="+init.UploadID, payload, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload part status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "upload part", resp, want)

	complete, _ := xml.Marshal(CompleteMultipartUpload{Parts: []CompletePart{{PartNumber: 1, ETag: resp.Header.Get("ETag")}}})
	resp, raw = s.doWithHeaders(t, http.MethodPost, "/kmsmpu/big", "uploadId="+init.UploadID, complete, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "complete", resp, want)

	resp, raw = s.doWithHeaders(t, http.MethodGet, "/kmsmpu/big", "", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, payload) {
		t.Fatalf("get status=%d len=%d", resp.StatusCode, len(raw))
	}
	assertKMSEcho(t, "get", resp, want)
}

func TestS3SSEKMSCopyObject(t *testing.T) {
	s := newS3TestServer(t)
	enableMasterKey(t)
	seedKMSBucket(t, "kmscp", "dst")

	payload := []byte("copy into kms")
	if resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmscp/src", "", payload, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d body=%s", resp.StatusCode, raw)
	}

	want := kmsEcho{keyID: "dst"}
	resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmscp/dst", "", nil, map[string]string{
		"x-amz-copy-source":            "/kmscp/src",
		"x-amz-server-side-encryption": "aws:kms",
		hdrKMSKeyID:                    "dst",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("copy status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "copy", resp, want)

	resp, raw = s.doWithHeaders(t, http.MethodGet, "/kmscp/dst", "", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, payload) {
		t.Fatalf("get status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "get", resp, want)
}

func TestS3BucketEncryptionKMS(t *testing.T) {
	s := newS3TestServer(t)
	enableMasterKey(t)
	seedKMSBucket(t, "kmsdef", "bkey")

	cfg := ServerSideEncryptionConfigurationXML{Rules: []SSERuleXML{{
		ApplyServerSideEncryptionByDefault: SSEByDefault{SSEAlgorithm: "aws:kms", KMSMasterKeyID: "arn:aws:kms:us-east-1:111122223333:key/bkey"},
		BucketKeyEnabled:                   true,
	}}}
	body, _ := xml.Marshal(cfg)

	resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmsdef", "encryption=", body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put encryption status=%d body=%s", resp.StatusCode, raw)
	}

	resp, raw = s.doWithHeaders(t, http.MethodGet, "/kmsdef", "encryption=", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get encryption status=%d body=%s", resp.StatusCode, raw)
	}
	var got ServerSideEncryptionConfigurationXML
	if err := xml.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	rule := got.Rules[0]
	if rule.ApplyServerSideEncryptionByDefault.SSEAlgorithm != "aws:kms" || rule.ApplyServerSideEncryptionByDefault.KMSMasterKeyID != "bkey" || !rule.BucketKeyEnabled {
		t.Fatalf("encryption=%+v", got)
	}

	payload := []byte("default kms")
	resp, raw = s.doWithHeaders(t, http.MethodPut, "/kmsdef/obj", "", payload, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put object status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "put", resp, kmsEcho{keyID: "bkey", bucketKey: "true"})

	resp, raw = s.doWithHeaders(t, http.MethodGet, "/kmsdef/obj", "", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, payload) {
		t.Fatalf("get status=%d body=%s", resp.StatusCode, raw)
	}
	assertKMSEcho(t, "get", resp, kmsEcho{keyID: "bkey", bucketKey: "true"})
}

func TestS3BucketEncryptionRejectsInvalidKMSKeyID(t *testing.T) {
	s := newS3TestServer(t)
	seedKMSBucket(t, "kmsbadid")

	cfg := ServerSideEncryptionConfigurationXML{Rules: []SSERuleXML{{
		ApplyServerSideEncryptionByDefault: SSEByDefault{SSEAlgorithm: "aws:kms", KMSMasterKeyID: "bad key"},
	}}}
	body, _ := xml.Marshal(cfg)

	resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmsbadid", "encryption=", body, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "<Code>InvalidArgument</Code>") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
}
