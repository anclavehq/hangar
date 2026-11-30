package s3

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3RangeReadsOnMultipartObject(t *testing.T) {
	allowSmallMultipartParts(t)
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "mprange"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	rng := rand.New(rand.NewSource(7))
	parts := [][]byte{make([]byte, 2500), make([]byte, 1800)}
	for _, p := range parts {
		rng.Read(p)
	}
	full := bytes.Join(parts, nil)

	resp := s.do(t, http.MethodPost, "/mprange/obj.bin", "uploads=", nil)
	var init InitiateMultipartUploadResult
	if err := xml.NewDecoder(resp.Body).Decode(&init); err != nil {
		t.Fatalf("decode init: %v", err)
	}
	resp.Body.Close()

	complete := "<CompleteMultipartUpload>"
	for i, p := range parts {
		q := "uploadId=" + init.UploadID + "&partNumber=" + strconv.Itoa(i+1)
		r := s.do(t, http.MethodPut, "/mprange/obj.bin", q, p)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("upload part %d status=%d", i+1, r.StatusCode)
		}
		complete += "<Part><PartNumber>" + strconv.Itoa(i+1) + "</PartNumber><ETag>" + r.Header.Get("ETag") + "</ETag></Part>"
	}
	complete += "</CompleteMultipartUpload>"

	resp = s.do(t, http.MethodPost, "/mprange/obj.bin", "uploadId="+init.UploadID, []byte(complete))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("complete status=%d", resp.StatusCode)
	}

	if config.ChunkSize() >= len(parts[0]) {
		t.Fatalf("test needs parts larger than the chunk size, chunk size is %d", config.ChunkSize())
	}

	partOne := int64(len(parts[0]))
	size := int64(len(full))

	tests := []struct {
		name  string
		query string
		rng   string
		start int64
		end   int64
	}{
		{name: "inside short tail chunk of part one", rng: "bytes=2100-2199", start: 2100, end: 2199},
		{name: "start of part two", rng: fmt.Sprintf("bytes=%d-%d", partOne, partOne+1500), start: partOne, end: partOne + 1500},
		{name: "second chunk of part two", rng: fmt.Sprintf("bytes=%d-", partOne+1100), start: partOne + 1100, end: size - 1},
		{name: "across part boundary", rng: fmt.Sprintf("bytes=%d-%d", partOne-100, partOne+100), start: partOne - 100, end: partOne + 100},
		{name: "suffix", rng: "bytes=-500", start: size - 500, end: size - 1},
		{name: "part number two", query: "partNumber=2", start: partOne, end: size - 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := s.sign(t, http.MethodGet, "/mprange/obj.bin", tc.query, nil)
			if tc.rng != "" {
				req.Header.Set("Range", tc.rng)
			}
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()

			if r.StatusCode != http.StatusPartialContent {
				t.Fatalf("status=%d want 206", r.StatusCode)
			}
			if !bytes.Equal(body, full[tc.start:tc.end+1]) {
				t.Fatalf("wrong bytes for %d-%d (got %d bytes)", tc.start, tc.end, len(body))
			}
		})
	}
}
