package accesslog

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/object"
	"github.com/sowahq/hangar/internal/testutil"
)

func setupLogging(t *testing.T, src, target string) {
	t.Helper()
	testutil.SetupServer(t)

	for _, name := range []string{src, target} {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("create bucket %s: %v", name, err)
		}
	}
	if err := bucket.PutLogging(src, &bucket.LoggingConfig{TargetBucket: target, TargetPrefix: "logs/"}); err != nil {
		t.Fatalf("put logging: %v", err)
	}

	w = newWriter()
	t.Cleanup(func() { w = newWriter() })
}

func logObjects(t *testing.T, target string) []string {
	t.Helper()
	res, err := object.ListObjectsV2(&object.ListObjectsV2Request{Bucket: target, Prefix: "logs/", MaxKeys: 1000})
	if err != nil {
		t.Fatalf("list %s: %v", target, err)
	}

	var bodies []string
	for _, obj := range res.Objects {
		got, err := object.GetObject(&object.GetObjectRequest{Bucket: target, Key: obj.Key})
		if err != nil {
			t.Fatalf("get %s: %v", obj.Key, err)
		}
		body, err := io.ReadAll(got.Reader)
		if err != nil {
			t.Fatalf("read %s: %v", obj.Key, err)
		}
		bodies = append(bodies, string(body))
	}
	return bodies
}

func TestEnqueueBatchesRecords(t *testing.T) {
	tests := []struct {
		name        string
		records     int
		wantSignal  bool
		wantObjects int
	}{
		{name: "small burst waits for the ticker", records: 50, wantSignal: false, wantObjects: 1},
		{name: "full batch signals an early flush", records: maxBatchRecords, wantSignal: true, wantObjects: 1},
		{name: "overflow splits into batches", records: maxBatchRecords + 1, wantSignal: true, wantObjects: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupLogging(t, "src", "tgt")

			for i := 0; i < tc.records; i++ {
				Enqueue(Record{When: time.Now(), SourceBucket: "src", Method: "GET", Path: "/src/k", Key: "k", Status: 200})
			}

			if got := len(w.flushCh) == 1; got != tc.wantSignal {
				t.Fatalf("flush signalled=%v want %v after %d records", got, tc.wantSignal, tc.records)
			}

			w.flush()

			bodies := logObjects(t, "tgt")
			if len(bodies) != tc.wantObjects {
				t.Fatalf("log objects=%d want %d", len(bodies), tc.wantObjects)
			}

			lines := 0
			for _, b := range bodies {
				lines += strings.Count(b, "\n")
			}
			if lines != tc.records {
				t.Fatalf("logged lines=%d want %d", lines, tc.records)
			}
		})
	}
}

func TestFailedBatchIsRetried(t *testing.T) {
	setupLogging(t, "rsrc", "rtgt")

	for i := 0; i < 10; i++ {
		Enqueue(Record{When: time.Now(), SourceBucket: "rsrc", Method: "PUT", Path: "/rsrc/k", Key: "k", Status: 200})
	}

	config.SetDiskSafeguardForTest(1<<62, 0, 0)
	w.flush()

	if got := len(w.buf["rsrc"]); got != 10 {
		t.Fatalf("records kept after failed flush=%d want 10", got)
	}
	if bodies := logObjects(t, "rtgt"); len(bodies) != 0 {
		t.Fatalf("unexpected log objects after failed flush: %d", len(bodies))
	}

	config.SetDiskSafeguardForTest(0, 0, 0)
	w.flush()

	bodies := logObjects(t, "rtgt")
	if len(bodies) != 1 || strings.Count(bodies[0], "\n") != 10 {
		t.Fatalf("retried flush wrote %d objects, want 1 with 10 lines", len(bodies))
	}
	if len(w.buf) != 0 {
		t.Fatalf("buffer not drained after successful retry: %d sources", len(w.buf))
	}
}

func TestLoggingConfigIsCachedAndInvalidated(t *testing.T) {
	setupLogging(t, "csrc", "ctgt")

	if _, err := bucket.CachedLogging("csrc"); err != nil {
		t.Fatalf("prime cache: %v", err)
	}
	if err := bucket.DeleteLogging("csrc"); err != nil {
		t.Fatalf("delete logging: %v", err)
	}

	Enqueue(Record{When: time.Now(), SourceBucket: "csrc", Method: "GET", Key: "k"})
	if len(w.buf) != 0 {
		t.Fatal("record enqueued after logging was disabled")
	}
}

func TestWarningLimiterSuppressesRepeats(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	interval := time.Minute

	steps := []struct {
		name           string
		at             time.Time
		wantLogged     bool
		wantSuppressed int
	}{
		{name: "first warning is logged", at: base, wantLogged: true},
		{name: "repeat inside interval is suppressed", at: base.Add(time.Second), wantLogged: false},
		{name: "second repeat inside interval is suppressed", at: base.Add(interval - time.Nanosecond), wantLogged: false},
		{name: "after interval logs with suppressed count", at: base.Add(interval), wantLogged: true, wantSuppressed: 2},
		{name: "counter resets after logging", at: base.Add(2 * interval), wantLogged: true, wantSuppressed: 0},
	}

	limiter := &warningLimiter{interval: interval}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			suppressed, logged := limiter.allow(step.at)
			if logged != step.wantLogged || suppressed != step.wantSuppressed {
				t.Fatalf("logged=%v suppressed=%d want logged=%v suppressed=%d", logged, suppressed, step.wantLogged, step.wantSuppressed)
			}
		})
	}
}
