package s3

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3HeadObjectRangeAndPartNumber(t *testing.T) {
	allowSmallMultipartParts(t)
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "headrange"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	simple := bytes.Repeat([]byte("s"), 100)
	resp := s.do(t, http.MethodPut, "/headrange/simple", "", simple)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d", resp.StatusCode)
	}

	const multiPath = "/headrange/multi"
	uploadID := s.initiateUpload(t, multiPath)
	etags := []string{
		s.uploadPart(t, multiPath, uploadID, 1, bytes.Repeat([]byte("a"), 30)),
		s.uploadPart(t, multiPath, uploadID, 2, bytes.Repeat([]byte("b"), 20)),
	}
	resp = s.do(t, http.MethodPost, multiPath, "uploadId="+uploadID, completeBody(t, etags))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("complete status=%d", resp.StatusCode)
	}

	tests := []struct {
		name             string
		path             string
		query            string
		rangeHeader      string
		wantStatus       int
		wantLength       string
		wantContentRange string
		wantPartsCount   string
	}{
		{name: "full object", path: "/headrange/simple", wantStatus: http.StatusOK, wantLength: "100"},
		{name: "byte range", path: "/headrange/simple", rangeHeader: "bytes=10-19", wantStatus: http.StatusPartialContent, wantLength: "10", wantContentRange: "bytes 10-19/100"},
		{name: "suffix range", path: "/headrange/simple", rangeHeader: "bytes=-5", wantStatus: http.StatusPartialContent, wantLength: "5", wantContentRange: "bytes 95-99/100"},
		{name: "unsatisfiable range", path: "/headrange/simple", rangeHeader: "bytes=500-600", wantStatus: http.StatusRequestedRangeNotSatisfiable, wantContentRange: "bytes */100"},
		{name: "malformed range ignored", path: "/headrange/simple", rangeHeader: "items=1-2", wantStatus: http.StatusOK, wantLength: "100"},
		{name: "part of simple object", path: "/headrange/simple", query: "partNumber=1", wantStatus: http.StatusOK, wantLength: "100", wantPartsCount: "1"},
		{name: "first part", path: multiPath, query: "partNumber=1", wantStatus: http.StatusPartialContent, wantLength: "30", wantContentRange: "bytes 0-29/50", wantPartsCount: "2"},
		{name: "second part", path: multiPath, query: "partNumber=2", wantStatus: http.StatusPartialContent, wantLength: "20", wantContentRange: "bytes 30-49/50", wantPartsCount: "2"},
		{name: "part out of range", path: multiPath, query: "partNumber=3", wantStatus: http.StatusRequestedRangeNotSatisfiable},
		{name: "invalid part number", path: multiPath, query: "partNumber=zero", wantStatus: http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := s.sign(t, http.MethodHead, tc.path, tc.query, nil)
			if tc.rangeHeader != "" {
				req.Header.Set("Range", tc.rangeHeader)
			}

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("head: %v", err)
			}
			resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d", resp.StatusCode, tc.wantStatus)
			}
			if tc.wantLength != "" && resp.Header.Get("Content-Length") != tc.wantLength {
				t.Fatalf("Content-Length=%q want %q", resp.Header.Get("Content-Length"), tc.wantLength)
			}
			if got := resp.Header.Get("Content-Range"); got != tc.wantContentRange {
				t.Fatalf("Content-Range=%q want %q", got, tc.wantContentRange)
			}
			if got := resp.Header.Get("x-amz-mp-parts-count"); got != tc.wantPartsCount {
				t.Fatalf("x-amz-mp-parts-count=%q want %q", got, tc.wantPartsCount)
			}
		})
	}
}
