package s3

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3RejectsKeysLongerThan1024Bytes(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "keylen"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	resp := s.do(t, http.MethodPut, "/keylen/source", "", []byte("src"))
	resp.Body.Close()

	atLimit := strings.Repeat("k", maxObjectKeyBytes)
	tooLong := atLimit + "k"
	multiByteTooLong := strings.Repeat("é", maxObjectKeyBytes/2) + "k"

	tests := []struct {
		name       string
		method     string
		key        string
		query      string
		copySource string
		wantStatus int
	}{
		{name: "put at the limit", method: http.MethodPut, key: atLimit, wantStatus: http.StatusOK},
		{name: "put one byte over", method: http.MethodPut, key: tooLong, wantStatus: http.StatusBadRequest},
		{name: "put counts bytes not runes", method: http.MethodPut, key: multiByteTooLong, wantStatus: http.StatusBadRequest},
		{name: "copy to a long key", method: http.MethodPut, key: tooLong, copySource: "/keylen/source", wantStatus: http.StatusBadRequest},
		{name: "multipart initiate", method: http.MethodPost, key: tooLong, query: "uploads=", wantStatus: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := s.sign(t, tt.method, "/keylen/"+tt.key, tt.query, []byte("body"))
			if tt.copySource != "" {
				req.Header.Set("x-amz-copy-source", tt.copySource)
			}

			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()

			if r.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d body=%s", r.StatusCode, tt.wantStatus, body)
			}
			if tt.wantStatus == http.StatusBadRequest && !strings.Contains(string(body), "<Code>KeyTooLongError</Code>") {
				t.Errorf("body misses KeyTooLongError: %s", body)
			}
		})
	}
}

func TestS3PostPolicyRejectsLongKey(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ppkeylen"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	body, ct := buildPostPolicyForm(t, s.key.AccessKeyID, s.key.SecretKey, "ppkeylen", strings.Repeat("p", maxObjectKeyBytes+1), []byte("hello"))
	req, _ := http.NewRequest(http.MethodPost, s.url+"/ppkeylen", body)
	req.Header.Set("Content-Type", ct)

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	rb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(rb), "KeyTooLongError") {
		t.Fatalf("status=%d body=%s want 400 KeyTooLongError", resp.StatusCode, rb)
	}
}
