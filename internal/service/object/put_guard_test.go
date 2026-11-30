package object

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestPutObjectBucketLookup(t *testing.T) {
	cases := []struct {
		name    string
		record  []byte
		wantErr bool
	}{
		{name: "missing bucket record writes without bucket settings", record: nil, wantErr: false},
		{name: "unreadable bucket record fails instead of skipping the quota", record: []byte("{broken"), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)

			if tc.record != nil {
				if err := database.LocalStore().Put([]byte("bucket:q"), tc.record); err != nil {
					t.Fatalf("seed bucket record: %v", err)
				}
			}

			_, err := PutObject(&PutObjectRequest{Bucket: "q", Key: "k", Body: bytes.NewReader([]byte("body")), ContentLength: 4})
			if gotErr := err != nil; gotErr != tc.wantErr {
				t.Fatalf("PutObject err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func waitForNodeUsage(t *testing.T) int64 {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if used := diskspace.Snapshot().NodeUsed; used >= 0 {
			return used
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("node usage never measured")
	return 0
}

func TestPutObjectStopsStreamingAtNodeCap(t *testing.T) {
	cases := []struct {
		name          string
		bodySize      int
		contentLength int64
		wantFull      bool
	}{
		{name: "unknown length body crossing the cap", bodySize: 256 << 10, contentLength: 0, wantFull: true},
		{name: "unknown length body under the cap", bodySize: 8 << 10, contentLength: 0, wantFull: false},
		{name: "declared length over the cap is refused up front", bodySize: 256 << 10, contentLength: 256 << 10, wantFull: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			t.Cleanup(func() {
				config.SetDiskSafeguardForTest(0, 0, 0)
				diskspace.InvalidateUsageCache()
			})

			config.SetDiskSafeguardForTest(0, 0, 1<<50)
			diskspace.InvalidateUsageCache()
			used := waitForNodeUsage(t)
			config.SetDiskSafeguardForTest(0, 0, used+(64<<10))

			body := bytes.Repeat([]byte{0}, tc.bodySize)
			for i := range body {
				body[i] = byte(i * 7 / 1024)
			}

			_, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "k", Body: bytes.NewReader(body), ContentLength: tc.contentLength, ContentType: "application/octet-stream"})
			if gotFull := errors.Is(err, ErrInsufficientStorage); gotFull != tc.wantFull {
				t.Fatalf("PutObject err=%v want insufficient storage=%v", err, tc.wantFull)
			}
			if !tc.wantFull && err != nil {
				t.Fatalf("PutObject: %v", err)
			}
		})
	}
}
