package replication_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/s3"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	srcBucket   = "src"
	dstBucket   = "dst"
	waitTimeout = 10 * time.Second
	pollEvery   = 2 * time.Millisecond
)

type targetProxy struct {
	down          atomic.Bool
	reject        atomic.Bool
	rejectDeletes atomic.Bool
	failKey       atomic.Pointer[string]
	failStatus    atomic.Int32
	sseStatus     atomic.Int32
	headStatus    atomic.Int32
	mu            sync.Mutex
	puts          map[string]int
	heads         map[string]int
	deletes       map[string]int
	holdKey       atomic.Pointer[string]
	held          chan struct{}
	release       chan struct{}
}

func (p *targetProxy) count(counter map[string]int, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	counter[key]++
}

func (p *targetProxy) putsOf(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.puts[key]
}

func (p *targetProxy) headsOf(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.heads[key]
}

func (p *targetProxy) bucketHeads() int {
	return p.headsOf("")
}

func (p *targetProxy) deletesOf(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.deletes[key]
}

func (p *targetProxy) totalPuts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, n := range p.puts {
		total += n
	}
	return total
}

func objectKeyOf(r *http.Request) string {
	path := strings.TrimPrefix(r.URL.Path, "/"+dstBucket)
	return strings.TrimPrefix(path, "/")
}

type harness struct {
	t       *testing.T
	proxy   *targetProxy
	outbox  *events.Outbox
	svc     *replication.Service
	cancel  context.CancelFunc
	target  replication.TargetView
	secret  string
	dataDir string
	cfg     replication.Config
}

func setupServerConfig(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "config.toml")
	contents := []byte(`data_directory = "` + tmp + `"

[api]
bind_addr = ":0"

[storage]
chunk_size = 1048576
enable_compression = false
sync_writes = false

[garbage_collection]
interval_hours = 24
`)
	if err := os.WriteFile(cfg, contents, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	if err := os.MkdirAll(config.ChunksPath(), 0o755); err != nil {
		t.Fatalf("MkdirAll chunks: %v", err)
	}
	t.Cleanup(func() {
		if db := database.LocalStore(); db != nil {
			_ = db.Close()
		}
	})
	return tmp
}

func startTargetServer(t *testing.T, proxy *targetProxy) string {
	t.Helper()

	app := s3.NewRouter(time.Now)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- app.Listener(ln) }()
	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(5 * time.Second)
		<-serveErr
	})

	backend, err := url.Parse("http://" + ln.Addr().String())
	if err != nil {
		t.Fatalf("parse backend url: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(backend)

	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := objectKeyOf(r)
		switch {
		case key != "" && r.Method == http.MethodPut:
			proxy.count(proxy.puts, key)
		case key != "" && r.Method == http.MethodHead:
			proxy.count(proxy.heads, key)
		case key != "" && r.Method == http.MethodDelete:
			proxy.count(proxy.deletes, key)
		case key == "" && r.Method == http.MethodHead:
			proxy.count(proxy.heads, "")
		}
		if status := proxy.headStatus.Load(); status != 0 && key == "" && r.Method == http.MethodHead {
			w.WriteHeader(int(status))
			return
		}
		if proxy.down.Load() {
			http.Error(w, "target down", http.StatusServiceUnavailable)
			return
		}
		if fail := proxy.failKey.Load(); fail != nil && *fail == key && (r.Method == http.MethodPut || r.Method == http.MethodDelete) {
			http.Error(w, "failing key", int(proxy.failStatus.Load()))
			return
		}
		if status := proxy.sseStatus.Load(); status != 0 && r.Header.Get("X-Amz-Server-Side-Encryption") != "" {
			http.Error(w, "server side encryption not supported", int(status))
			return
		}
		if key != "" && r.Method == http.MethodDelete && proxy.rejectDeletes.Load() {
			http.Error(w, "rejected", http.StatusConflict)
			return
		}
		if key != "" && r.Method == http.MethodPut && proxy.reject.Load() {
			http.Error(w, "rejected", http.StatusBadRequest)
			return
		}
		if hold := proxy.holdKey.Load(); hold != nil && *hold == key && r.Method == http.MethodPut {
			proxy.held <- struct{}{}
			select {
			case <-proxy.release:
			case <-r.Context().Done():
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	t.Cleanup(func() { close(proxy.release) })
	return front.URL
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWithKMS(t, nil)
}

// newHarnessWithKMS runs the harness without a master key on the KMS backend that install
// returns; a nil install keeps the built-in KMS and a master key.
func newHarnessWithKMS(t *testing.T, install func(t *testing.T) sse.Backend) *harness {
	t.Helper()

	dataDir := setupServerConfig(t)
	if install == nil {
		master := make([]byte, 32)
		if _, err := rand.Read(master); err != nil {
			t.Fatalf("rand: %v", err)
		}
		config.SetMasterKeyForTest(master)
		t.Cleanup(func() { config.SetMasterKeyForTest(nil) })
		if err := sse.Bootstrap(master); err != nil {
			t.Fatalf("sse bootstrap: %v", err)
		}
	} else {
		config.SetMasterKeyForTest(nil)
		sse.Install(install(t))
		t.Cleanup(func() { sse.Install(nil) })
	}

	for _, name := range []string{srcBucket, dstBucket} {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := bucket.UpdateVersioning(name, true); err != nil {
			t.Fatalf("version %s: %v", name, err)
		}
	}

	proxy := &targetProxy{puts: map[string]int{}, heads: map[string]int{}, deletes: map[string]int{}, held: make(chan struct{}, 16), release: make(chan struct{})}
	endpoint := startTargetServer(t, proxy)

	key, err := auth.CreateS3Key([]string{auth.PermRead, auth.PermWrite, auth.PermDelete, auth.PermReplication}, []string{dstBucket})
	if err != nil {
		t.Fatalf("create target key: %v", err)
	}

	target, err := replication.AddTarget(context.Background(), srcBucket, replication.TargetInput{
		Endpoint:     endpoint,
		TargetBucket: dstBucket,
		AccessKeyID:  key.AccessKeyID,
		SecretKey:    key.SecretKey,
	})
	if err != nil {
		t.Fatalf("AddTarget: %v", err)
	}

	h := &harness{t: t, proxy: proxy, target: target, secret: key.SecretKey, dataDir: dataDir}
	h.openOutbox()
	h.start()
	t.Cleanup(func() {
		h.stop()
		replication.Install(nil)
		events.Install(nil)
	})
	return h
}

func (h *harness) openOutbox() {
	h.t.Helper()
	o, err := events.Open(database.LocalStore())
	if err != nil {
		h.t.Fatalf("events.Open: %v", err)
	}
	h.outbox = o
	events.Install(o)
}

func (h *harness) start() {
	h.t.Helper()
	cfg := h.cfg
	cfg.MinBackoff, cfg.MaxBackoff = time.Millisecond, 5*time.Millisecond
	if cfg.HealInterval == 0 {
		cfg.HealInterval = time.Hour
	}
	svc, err := replication.New(h.outbox, cfg)
	if err != nil {
		h.t.Fatalf("replication.New: %v", err)
	}
	if err := h.outbox.RetainConsumers(svc.ConsumerNames()); err != nil {
		h.t.Fatalf("RetainConsumers: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	replication.Install(svc)
	svc.Start(ctx)
	h.svc, h.cancel = svc, cancel
}

func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	h.svc.Wait()
	h.cancel = nil
}

func (h *harness) restart() {
	h.t.Helper()
	h.stop()
	h.openOutbox()
	h.start()
}

func (h *harness) configure(rules ...bucket.ReplicationRule) {
	h.t.Helper()
	for i := range rules {
		rules[i].TargetARN = h.target.ARN
		rules[i].Enabled = true
	}
	if err := replication.Configure(context.Background(), srcBucket, bucket.ReplicationConfiguration{Rules: rules}); err != nil {
		h.t.Fatalf("Configure: %v", err)
	}
}

func (h *harness) put(key, body string, mutate ...func(*object.PutObjectRequest)) *object.PutObjectResponse {
	h.t.Helper()
	req := &object.PutObjectRequest{Bucket: srcBucket, Key: key, Body: strings.NewReader(body), ContentLength: int64(len(body)), ContentType: "text/plain"}
	for _, m := range mutate {
		m(req)
	}
	res, err := object.PutObject(req)
	if err != nil {
		h.t.Fatalf("put %s: %v", key, err)
	}
	return res
}

func (h *harness) putBytes(key string, body []byte) *object.PutObjectResponse {
	h.t.Helper()
	res, err := object.PutObject(&object.PutObjectRequest{Bucket: srcBucket, Key: key, Body: bytes.NewReader(body), ContentLength: int64(len(body)), ContentType: "application/octet-stream"})
	if err != nil {
		h.t.Fatalf("put %s: %v", key, err)
	}
	return res
}

func (h *harness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(pollEvery)
	}
}

func sourceStatus(bucketName, key, versionID string) string {
	m, err := object.GetVersionMetadata(bucketName, key, versionID)
	if err != nil {
		return ""
	}
	return m.ReplicationStatus
}

func (h *harness) waitStatus(key, versionID, want string) {
	h.t.Helper()
	h.waitFor(key+"@"+versionID+" "+want, func() bool { return sourceStatus(srcBucket, key, versionID) == want })
}

func targetVersion(key, versionID string) (*storage.Metadatas, error) {
	return object.GetVersionMetadata(dstBucket, key, versionID)
}

func readTarget(t *testing.T, key, versionID string) string {
	t.Helper()
	res, err := object.GetObject(&object.GetObjectRequest{Bucket: dstBucket, Key: key, VersionID: versionID})
	if err != nil {
		t.Fatalf("read target %s@%s: %v", key, versionID, err)
	}
	if closer, ok := res.Reader.(io.Closer); ok {
		defer closer.Close()
	}
	raw, err := io.ReadAll(res.Reader)
	if err != nil {
		t.Fatalf("read target body %s: %v", key, err)
	}
	return string(raw)
}

func (h *harness) status() replication.TargetStatus {
	h.t.Helper()
	statuses, err := replication.Status(srcBucket)
	if err != nil {
		h.t.Fatalf("Status: %v", err)
	}
	if len(statuses) != 1 {
		h.t.Fatalf("statuses = %+v, want one target", statuses)
	}
	return statuses[0]
}

func (h *harness) drain() {
	h.t.Helper()
	h.waitFor("an empty backlog", func() bool {
		statuses, err := replication.Status(srcBucket)
		return err == nil && len(statuses) == 1 && statuses[0].Backlog == 0
	})
}

func isNotFound(err error) bool {
	return errors.Is(err, storage.ErrVersionNotFound) || errors.Is(err, storage.ErrMetadataNotFound)
}
