package s3

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func crc32Base64(b []byte) string {
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], crc32.ChecksumIEEE(b))
	return base64.StdEncoding.EncodeToString(out[:])
}

func checksumBase64(t *testing.T, algo string, b []byte) string {
	t.Helper()
	h := newChecksumHash(algo)
	if h == nil {
		t.Fatalf("unknown algo %s", algo)
	}
	h.Write(b)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e ErrorXML
	if err := xml.Unmarshal(body, &e); err != nil {
		return ""
	}
	return e.Code
}

func TestChecksumHashKnownVectors(t *testing.T) {
	input := []byte("123456789")

	tests := []struct {
		algo string
		want []byte
	}{
		{algo: "crc32", want: binary.BigEndian.AppendUint32(nil, 0xcbf43926)},
		{algo: "crc32c", want: binary.BigEndian.AppendUint32(nil, 0xe3069283)},
		{algo: "crc64nvme", want: binary.BigEndian.AppendUint64(nil, 0xae8b14860a799888)},
		{algo: "sha1", want: func() []byte { s := sha1.Sum(input); return s[:] }()},
		{algo: "sha256", want: func() []byte { s := sha256.Sum256(input); return s[:] }()},
	}

	for _, tc := range tests {
		t.Run(tc.algo, func(t *testing.T) {
			h := newChecksumHash(tc.algo)
			h.Write(input)
			if got := h.Sum(nil); !bytes.Equal(got, tc.want) {
				t.Fatalf("%s(123456789) = %x want %x", tc.algo, got, tc.want)
			}
		})
	}
}

func TestS3PutObjectVerifiesChecksumHeaders(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cksum"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	content := []byte("checksummed payload")
	other := []byte("something else")

	tests := []struct {
		name       string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{name: "crc32 ok", headers: map[string]string{"x-amz-checksum-crc32": checksumBase64(t, "crc32", content)}, wantStatus: http.StatusOK},
		{name: "crc32c ok", headers: map[string]string{"x-amz-checksum-crc32c": checksumBase64(t, "crc32c", content)}, wantStatus: http.StatusOK},
		{name: "crc64nvme ok", headers: map[string]string{"x-amz-checksum-crc64nvme": checksumBase64(t, "crc64nvme", content)}, wantStatus: http.StatusOK},
		{name: "sha1 ok", headers: map[string]string{"x-amz-checksum-sha1": checksumBase64(t, "sha1", content)}, wantStatus: http.StatusOK},
		{name: "sha256 ok", headers: map[string]string{"x-amz-checksum-sha256": checksumBase64(t, "sha256", content)}, wantStatus: http.StatusOK},
		{name: "crc32 mismatch", headers: map[string]string{"x-amz-checksum-crc32": checksumBase64(t, "crc32", other)}, wantStatus: http.StatusBadRequest, wantCode: "BadDigest"},
		{name: "crc64nvme mismatch", headers: map[string]string{"x-amz-checksum-crc64nvme": checksumBase64(t, "crc64nvme", other)}, wantStatus: http.StatusBadRequest, wantCode: "BadDigest"},
		{name: "sha256 mismatch", headers: map[string]string{"x-amz-checksum-sha256": checksumBase64(t, "sha256", other)}, wantStatus: http.StatusBadRequest, wantCode: "BadDigest"},
		{name: "invalid base64", headers: map[string]string{"x-amz-checksum-crc32": "not base64!"}, wantStatus: http.StatusBadRequest, wantCode: "InvalidRequest"},
		{name: "wrong digest length", headers: map[string]string{"x-amz-checksum-sha256": checksumBase64(t, "crc32", content)}, wantStatus: http.StatusBadRequest, wantCode: "InvalidRequest"},
		{
			name: "two checksum headers",
			headers: map[string]string{
				"x-amz-checksum-crc32":  checksumBase64(t, "crc32", content),
				"x-amz-checksum-sha256": checksumBase64(t, "sha256", content),
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidRequest",
		},
		{name: "malformed content-md5", headers: map[string]string{"Content-MD5": "abc"}, wantStatus: http.StatusBadRequest, wantCode: "InvalidDigest"},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := "/cksum/obj-" + strconv.Itoa(i)
			req := s.sign(t, http.MethodPut, path, "", content)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()

			if r.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", r.StatusCode, tc.wantStatus, body)
			}
			if tc.wantCode != "" && errorCode(t, body) != tc.wantCode {
				t.Fatalf("code=%q want %q body=%s", errorCode(t, body), tc.wantCode, body)
			}

			head := s.do(t, http.MethodHead, path, "", nil)
			head.Body.Close()
			stored := head.StatusCode == http.StatusOK
			if stored != (tc.wantStatus == http.StatusOK) {
				t.Fatalf("object stored=%v after status %d", stored, r.StatusCode)
			}
		})
	}
}

func TestS3UploadPartVerifiesChecksum(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "partck"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	resp := s.do(t, http.MethodPost, "/partck/f.bin", "uploads=", nil)
	var init InitiateMultipartUploadResult
	if err := xml.NewDecoder(resp.Body).Decode(&init); err != nil {
		t.Fatalf("decode init: %v", err)
	}
	resp.Body.Close()

	part := bytes.Repeat([]byte("p"), 64)
	req := s.sign(t, http.MethodPut, "/partck/f.bin", "partNumber=1&uploadId="+init.UploadID, part)
	req.Header.Set("x-amz-checksum-crc32", crc32Base64([]byte("not the part")))
	r, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()

	if r.StatusCode != http.StatusBadRequest || errorCode(t, body) != "BadDigest" {
		t.Fatalf("status=%d body=%s want 400 BadDigest", r.StatusCode, body)
	}
}

func unsignedTrailerBody(decoded []byte, trailers ...string) []byte {
	var body bytes.Buffer
	fmt.Fprintf(&body, "%x\r\n", len(decoded))
	body.Write(decoded)
	body.WriteString("\r\n0\r\n")
	for _, tr := range trailers {
		body.WriteString(tr + "\r\n")
	}
	body.WriteString("\r\n")
	return body.Bytes()
}

func TestS3AwsChunkedVerifiesTrailerAndLength(t *testing.T) {
	s := newS3TestServer(t)
	decoded := []byte("trailer checked payload")

	headers, _, _, _, _ := chunkedSetup(t, s, "trck", "/trck/o.txt", PayloadStreamingUnsignedTrailer, len(decoded))
	contentMD5 := md5.Sum(decoded)

	tests := []struct {
		name       string
		declared   int
		body       []byte
		md5        string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "matching trailer accepted",
			declared:   len(decoded),
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded)),
			wantStatus: http.StatusOK,
		},
		{
			name:       "wrong trailer checksum rejected",
			declared:   len(decoded),
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64([]byte("other"))),
			wantStatus: http.StatusBadRequest,
			wantCode:   "BadDigest",
		},
		{
			name:       "declared trailer missing",
			declared:   len(decoded),
			body:       unsignedTrailerBody(decoded),
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidRequest",
		},
		{
			name:       "undeclared trailer checksum rejected",
			declared:   len(decoded),
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded), "x-amz-checksum-sha256:"+checksumBase64(t, "sha256", decoded)),
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidRequest",
		},
		{
			name:       "content-md5 checked on decoded payload",
			declared:   len(decoded),
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded)),
			md5:        base64.StdEncoding.EncodeToString(make([]byte, md5.Size)),
			wantStatus: http.StatusBadRequest,
			wantCode:   "BadDigest",
		},
		{
			name:       "matching content-md5 accepted",
			declared:   len(decoded),
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded)),
			md5:        base64.StdEncoding.EncodeToString(contentMD5[:]),
			wantStatus: http.StatusOK,
		},
		{
			name:       "declared length larger than payload",
			declared:   len(decoded) + 10,
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded)),
			wantStatus: http.StatusBadRequest,
			wantCode:   "IncompleteBody",
		},
		{
			name:       "declared length smaller than payload",
			declared:   2,
			body:       unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded)),
			wantStatus: http.StatusBadRequest,
			wantCode:   "EntityTooLarge",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := headers.Clone()
			h.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(tc.declared))
			if tc.md5 != "" {
				h.Set("Content-MD5", tc.md5)
			}

			resp := doChunkedPut(t, s, "/trck/o.txt", h, signAllHeaders(t, s, "/trck/o.txt", h), tc.body)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantCode != "" && errorCode(t, body) != tc.wantCode {
				t.Fatalf("code=%q want %q body=%s", errorCode(t, body), tc.wantCode, body)
			}
		})
	}
}

func TestS3AwsChunkedRequiresDecodedLength(t *testing.T) {
	s := newS3TestServer(t)
	decoded := []byte("no declared length")

	headers, _, _, _, _ := chunkedSetup(t, s, "nolen", "/nolen/o.txt", PayloadStreamingUnsignedTrailer, len(decoded))
	headers.Del("X-Amz-Decoded-Content-Length")

	resp := doChunkedPut(t, s, "/nolen/o.txt", headers, signAllHeaders(t, s, "/nolen/o.txt", headers), unsignedTrailerBody(decoded, "x-amz-checksum-crc32:"+crc32Base64(decoded)))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusLengthRequired || errorCode(t, body) != "MissingContentLength" {
		t.Fatalf("status=%d body=%s want 411 MissingContentLength", resp.StatusCode, body)
	}
}

func signAllHeaders(t *testing.T, s *s3TestServer, path string, headers http.Header) string {
	t.Helper()

	signed := make([]string, 0, len(headers))
	for name := range headers {
		signed = append(signed, strings.ToLower(name))
	}

	amzDate := headers.Get("X-Amz-Date")
	date := amzDate[:8]
	region := "us-east-1"

	sigReq := &Request{Method: http.MethodPut, Path: path, Headers: headers}
	cr, joined, err := CanonicalRequest(sigReq, signed, headers.Get("X-Amz-Content-Sha256"))
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	sts := StringToSign(amzDate, date, region, "s3", sha256Hex(cr))
	sig := Sign(sts, DeriveSigningKey(s.key.SecretKey, date, region, "s3"))

	return "AWS4-HMAC-SHA256 Credential=" + s.key.AccessKeyID + "/" + date + "/" + region + "/s3/aws4_request," +
		"SignedHeaders=" + joined + ",Signature=" + sig
}

func TestS3ObjectChecksumOnlyOnValidatedFullResponses(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ckget"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	content := []byte("checksum returned only for full validated reads")
	put := s.sign(t, http.MethodPut, "/ckget/obj", "", content)
	put.Header.Set("x-amz-checksum-crc64nvme", checksumBase64(t, "crc64nvme", content))
	if r, err := s.client.Do(put); err != nil || r.StatusCode != http.StatusOK {
		t.Fatalf("put: status=%v err=%v", r, err)
	}

	tests := []struct {
		name         string
		method       string
		headers      map[string]string
		wantChecksum bool
	}{
		{name: "get with checksum mode", method: http.MethodGet, headers: map[string]string{"x-amz-checksum-mode": "ENABLED"}, wantChecksum: true},
		{name: "head with checksum mode", method: http.MethodHead, headers: map[string]string{"x-amz-checksum-mode": "ENABLED"}, wantChecksum: true},
		{name: "get without checksum mode", method: http.MethodGet},
		{name: "ranged get with checksum mode", method: http.MethodGet, headers: map[string]string{"x-amz-checksum-mode": "ENABLED", "Range": "bytes=0-9"}},
		{name: "ranged head with checksum mode", method: http.MethodHead, headers: map[string]string{"x-amz-checksum-mode": "ENABLED", "Range": "bytes=5-"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := s.sign(t, tc.method, "/ckget/obj", "", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			r.Body.Close()

			got := r.Header.Get("x-amz-checksum-crc64nvme") != ""
			if got != tc.wantChecksum || (r.Header.Get("x-amz-checksum-type") != "") != tc.wantChecksum {
				t.Fatalf("status=%d checksum header present=%v want %v", r.StatusCode, got, tc.wantChecksum)
			}
		})
	}
}
