package s3

import (
	"io"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3PutBeyondQuotaIsEntityTooLarge(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "quota"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	if _, err := bucket.UpdateQuota("quota", 10, 2); err != nil {
		t.Fatalf("quota: %v", err)
	}

	tests := []struct {
		name     string
		key      string
		body     string
		wantCode int
		wantErr  string
	}{
		{name: "within quota", key: "a.txt", body: "12345", wantCode: http.StatusOK},
		{name: "over byte quota", key: "b.txt", body: "12345678901234", wantCode: http.StatusRequestEntityTooLarge, wantErr: "EntityTooLarge"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := s.do(t, http.MethodPut, "/quota/"+tc.key, "", []byte(tc.body))
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != tc.wantCode {
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tc.wantCode, body)
			}
			if tc.wantErr != "" && errorCode(t, body) != tc.wantErr {
				t.Fatalf("code=%q want=%q", errorCode(t, body), tc.wantErr)
			}
		})
	}
}
