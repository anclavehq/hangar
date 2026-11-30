package s3

import (
	"bytes"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func allowSmallMultipartParts(t *testing.T) {
	t.Helper()
	setMinMultipartPartSize(t, 1)
}

func setMinMultipartPartSize(t *testing.T, size int64) {
	t.Helper()

	previous := minMultipartPartSize
	minMultipartPartSize = size
	t.Cleanup(func() { minMultipartPartSize = previous })
}

func (s *s3TestServer) initiateUpload(t *testing.T, path string) string {
	t.Helper()

	status, body := s.doRawPath(t, s.signRawPath(t, http.MethodPost, path, "uploads=", nil))

	var init InitiateMultipartUploadResult
	if err := xml.Unmarshal(body, &init); err != nil || init.UploadID == "" {
		t.Fatalf("initiate %s: status=%d err=%v body=%s", path, status, err, body)
	}
	return init.UploadID
}

func (s *s3TestServer) uploadPart(t *testing.T, path, uploadID string, number int, body []byte) string {
	t.Helper()

	resp := s.do(t, http.MethodPut, path, "partNumber="+strconv.Itoa(number)+"&uploadId="+uploadID, body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload part %d status=%d", number, resp.StatusCode)
	}
	return resp.Header.Get("ETag")
}

func completeBody(t *testing.T, etags []string) []byte {
	t.Helper()

	req := CompleteMultipartUpload{}
	for i, etag := range etags {
		req.Parts = append(req.Parts, CompletePart{PartNumber: i + 1, ETag: etag})
	}

	body, err := xml.Marshal(req)
	if err != nil {
		t.Fatalf("marshal complete: %v", err)
	}
	return body
}

func TestS3ListPartsPagination(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "lsparts"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	const path = "/lsparts/obj"
	uploadID := s.initiateUpload(t, path)
	for n := 1; n <= 5; n++ {
		s.uploadPart(t, path, uploadID, n, []byte("part-"+strconv.Itoa(n)))
	}

	tests := []struct {
		name          string
		query         string
		wantStatus    int
		wantParts     []int
		wantTruncated bool
		wantNext      int
		wantMax       int
	}{
		{name: "default lists all", query: "", wantStatus: http.StatusOK, wantParts: []int{1, 2, 3, 4, 5}, wantNext: 5, wantMax: 1000},
		{name: "first page", query: "&max-parts=2", wantStatus: http.StatusOK, wantParts: []int{1, 2}, wantTruncated: true, wantNext: 2, wantMax: 2},
		{name: "middle page", query: "&max-parts=2&part-number-marker=2", wantStatus: http.StatusOK, wantParts: []int{3, 4}, wantTruncated: true, wantNext: 4, wantMax: 2},
		{name: "last page", query: "&max-parts=2&part-number-marker=4", wantStatus: http.StatusOK, wantParts: []int{5}, wantNext: 5, wantMax: 2},
		{name: "exact fit is not truncated", query: "&max-parts=5", wantStatus: http.StatusOK, wantParts: []int{1, 2, 3, 4, 5}, wantNext: 5, wantMax: 5},
		{name: "marker past end", query: "&part-number-marker=9", wantStatus: http.StatusOK, wantMax: 1000},
		{name: "invalid max-parts", query: "&max-parts=abc", wantStatus: http.StatusBadRequest},
		{name: "negative marker", query: "&part-number-marker=-1", wantStatus: http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := s.do(t, http.MethodGet, path, "uploadId="+uploadID+tc.query, nil)
			defer resp.Body.Close()

			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantStatus != http.StatusOK {
				return
			}

			var out ListPartsResult
			if err := xml.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode: %v", err)
			}

			var got []int
			for _, p := range out.Parts {
				got = append(got, p.PartNumber)
			}

			if !equalInts(got, tc.wantParts) || out.IsTruncated != tc.wantTruncated || out.NextPartNumberMarker != tc.wantNext || out.MaxParts != tc.wantMax {
				t.Fatalf("parts=%v truncated=%v next=%d max=%d, want parts=%v truncated=%v next=%d max=%d",
					got, out.IsTruncated, out.NextPartNumberMarker, out.MaxParts, tc.wantParts, tc.wantTruncated, tc.wantNext, tc.wantMax)
			}
		})
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestS3CompleteMultipartEntityTooSmall(t *testing.T) {
	setMinMultipartPartSize(t, 32)
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "toosmall"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	big := bytes.Repeat([]byte("b"), 32)
	small := bytes.Repeat([]byte("s"), 8)

	tests := []struct {
		name       string
		parts      [][]byte
		wantStatus int
		wantCode   string
	}{
		{name: "single small part is allowed", parts: [][]byte{small}, wantStatus: http.StatusOK},
		{name: "small last part is allowed", parts: [][]byte{big, small}, wantStatus: http.StatusOK},
		{name: "small first part is rejected", parts: [][]byte{small, big}, wantStatus: http.StatusBadRequest, wantCode: "EntityTooSmall"},
		{name: "small middle part is rejected", parts: [][]byte{big, small, big}, wantStatus: http.StatusBadRequest, wantCode: "EntityTooSmall"},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := "/toosmall/obj-" + strconv.Itoa(i)
			uploadID := s.initiateUpload(t, path)

			var etags []string
			for n, body := range tc.parts {
				etags = append(etags, s.uploadPart(t, path, uploadID, n+1, body))
			}

			resp := s.do(t, http.MethodPost, path, "uploadId="+uploadID, completeBody(t, etags))
			defer resp.Body.Close()

			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantCode != "" && !bytes.Contains(body, []byte("<Code>"+tc.wantCode+"</Code>")) {
				t.Fatalf("body %s lacks code %s", body, tc.wantCode)
			}
		})
	}
}

func TestS3ListMultipartUploadsEncodingType(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "mpuenc"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	key := "dir/a b(1).bin"
	uploadID := s.initiateUpload(t, "/mpuenc/"+(&url.URL{Path: key}).EscapedPath())

	tests := []struct {
		name       string
		query      string
		wantStatus int
		wantKey    string
		wantEnc    string
	}{
		{name: "raw keys by default", query: "uploads=", wantStatus: http.StatusOK, wantKey: key},
		{name: "url encoded keys", query: "uploads=&encoding-type=url", wantStatus: http.StatusOK, wantKey: uriEncode(key, false), wantEnc: "url"},
		{name: "unknown encoding rejected", query: "uploads=&encoding-type=base64", wantStatus: http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := s.do(t, http.MethodGet, "/mpuenc", tc.query, nil)
			defer resp.Body.Close()

			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantStatus != http.StatusOK {
				return
			}

			var out ListMultipartUploadsResult
			if err := xml.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if len(out.Uploads) != 1 || out.Uploads[0].Key != tc.wantKey || out.Uploads[0].UploadID != uploadID || out.EncodingType != tc.wantEnc {
				t.Fatalf("uploads=%+v encoding=%q, want key %q encoding %q", out.Uploads, out.EncodingType, tc.wantKey, tc.wantEnc)
			}
		})
	}
}
