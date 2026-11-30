package s3

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/anclavehq/hangar/pkg/ioutils"
)

const stalledDownloadSize = 8 << 20

func TestS3ShutdownAbortsADownloadTheClientStoppedReading(t *testing.T) {
	tests := []struct {
		name string
		rng  string
	}{
		{name: "whole object"},
		{name: "byte range", rng: "bytes=1-8388606"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "big"}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}
			body := make([]byte, stalledDownloadSize)
			if _, err := rand.Read(body); err != nil {
				t.Fatalf("rand: %v", err)
			}
			if _, err := object.PutObject(&object.PutObjectRequest{Bucket: "big", Key: "blob", Body: bytes.NewReader(body), ContentLength: int64(len(body))}); err != nil {
				t.Fatalf("put: %v", err)
			}

			app := NewRouter(func() time.Time { return testNow })
			s := startListeningS3Server(t, app, ioutils.DefaultConnTimeouts)

			req := s.sign(t, http.MethodGet, "/big/blob", "", nil)
			if tt.rng != "" {
				req.Header.Set("Range", tt.rng)
			}
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			defer resp.Body.Close()
			if _, err := resp.Body.Read(make([]byte, 1)); err != nil {
				t.Fatalf("read first byte: %v", err)
			}

			if err := app.ShutdownWithTimeout(5 * time.Second); err != nil {
				t.Fatalf("shutdown with a stalled download in flight: %v", err)
			}
		})
	}
}
