package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/events"
	"github.com/sowahq/hangar/internal/service/object"
	"github.com/sowahq/hangar/internal/testutil"
)

type flakyWebhook struct {
	mu        sync.Mutex
	failFirst int
	calls     int
	auth      []string
	keys      []string
}

func (f *flakyWebhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if f.calls <= f.failFirst {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	var msg eventMessage
	if err := json.Unmarshal(body, &msg); err != nil || len(msg.Records) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.keys = append(f.keys, msg.Records[0].S3.Object.Key)
	w.WriteHeader(http.StatusNoContent)
}

func (f *flakyWebhook) delivered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.keys...)
}

func startNotifier(t *testing.T, endpoint string, rules []bucket.NotificationRule) *Service {
	t.Helper()
	testutil.SetupServer(t)

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "hooked"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := bucket.PutNotification("hooked", bucket.NotificationConfiguration{Rules: rules}); err != nil {
		t.Fatalf("PutNotification: %v", err)
	}

	outbox, err := events.Open(database.LocalStore())
	if err != nil {
		t.Fatalf("events.Open: %v", err)
	}
	svc, err := New(outbox, Config{
		Webhooks:    []config.NotifyWebhook{{ID: "hook", Endpoint: endpoint, AuthToken: "tok", QueueLimit: 1000}},
		Concurrency: 2,
		Region:      "us-east-1",
		MinBackoff:  time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events.Install(outbox)
	Install(svc)

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-stopped
		events.Install(nil)
		Install(nil)
	})
	return svc
}

func putObject(t *testing.T, key string) {
	t.Helper()
	if _, err := object.PutObject(&object.PutObjectRequest{Bucket: "hooked", Key: key, Body: bytes.NewReader([]byte(key))}); err != nil {
		t.Fatalf("PutObject %s: %v", key, err)
	}
}

func waitForKeys(t *testing.T, hook *flakyWebhook, want int) []string {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		got := hook.delivered()
		if len(got) >= want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("webhook received %v, want %d events", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWebhookRetriesUntilDeliveredInOrder(t *testing.T) {
	hook := &flakyWebhook{failFirst: 2}
	srv := httptest.NewServer(hook)
	defer srv.Close()

	svc := startNotifier(t, srv.URL, []bucket.NotificationRule{{ID: "all", TargetID: "hook", Events: []string{"s3:ObjectCreated:*"}}})

	keys := []string{"a", "b", "c"}
	for _, k := range keys {
		putObject(t, k)
	}

	got := waitForKeys(t, hook, len(keys))
	for i, k := range keys {
		if got[i] != k {
			t.Fatalf("delivery order %v want %v", got, keys)
		}
	}

	hook.mu.Lock()
	for _, a := range hook.auth {
		if a != "Bearer tok" {
			t.Errorf("Authorization=%q want Bearer tok", a)
		}
	}
	hook.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for {
		statuses, err := svc.Status()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		st := statuses[0]
		if st.Backlog == 0 {
			if st.Delivered != uint64(len(keys)) || st.LastError == "" || st.LastErrorAt == nil {
				t.Fatalf("status=%+v want %d delivered and the failures recorded", st, len(keys))
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("backlog never drained: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWebhookOnlyReceivesMatchingEvents(t *testing.T) {
	hook := &flakyWebhook{}
	srv := httptest.NewServer(hook)
	defer srv.Close()

	startNotifier(t, srv.URL, []bucket.NotificationRule{{ID: "logs", TargetID: "hook", Events: []string{"s3:ObjectCreated:Put"}, Prefix: "logs/", Suffix: ".gz"}})

	for _, k := range []string{"logs/a.txt", "data/b.gz", "logs/c.gz"} {
		putObject(t, k)
	}
	if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: "hooked", Key: "logs/c.gz"}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	putObject(t, "logs/d.gz")

	got := waitForKeys(t, hook, 2)
	if len(got) != 2 || got[0] != "logs/c.gz" || got[1] != "logs/d.gz" {
		t.Fatalf("delivered %v want [logs/c.gz logs/d.gz]", got)
	}
}

func TestServiceWithoutWebhooksStartsNoConsumer(t *testing.T) {
	testutil.SetupDB(t)

	outbox, err := events.Open(database.LocalStore())
	if err != nil {
		t.Fatalf("events.Open: %v", err)
	}
	svc, err := New(outbox, Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if svc.HasTargets() || outbox.HasConsumers() {
		t.Fatal("service without webhooks subscribed to the outbox")
	}

	done := make(chan struct{})
	go func() {
		svc.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run without webhooks did not return")
	}
}
