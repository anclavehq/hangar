package http

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/s3"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func startS3Target(t *testing.T) (string, *auth.S3Key) {
	t.Helper()

	app := s3.Router()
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

	key, err := auth.CreateS3Key([]string{auth.PermAdmin}, nil)
	if err != nil {
		t.Fatalf("create s3 key: %v", err)
	}
	return "http://" + ln.Addr().String(), key
}

func createBuckets(t *testing.T, versioned map[string]bool) {
	t.Helper()
	for name, enabled := range versioned {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if enabled {
			if _, err := bucket.UpdateVersioning(name, true); err != nil {
				t.Fatalf("version %s: %v", name, err)
			}
		}
	}
}

func remoteTargetBody(t *testing.T, endpoint, targetBucket string, key *auth.S3Key) io.Reader {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"endpoint":      endpoint,
		"target_bucket": targetBucket,
		"access_key_id": key.AccessKeyID,
		"secret_key":    key.SecretKey,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return bytes.NewReader(body)
}

func TestAdminRemoteTargetValidation(t *testing.T) {
	tests := []struct {
		name         string
		masterKey    bool
		targetBucket string
		wantStatus   int
	}{
		{name: "no master key", masterKey: false, targetBucket: "dst", wantStatus: http.StatusServiceUnavailable},
		{name: "unversioned target", masterKey: true, targetBucket: "plain", wantStatus: http.StatusBadRequest},
		{name: "missing target bucket", masterKey: true, targetBucket: "absent", wantStatus: http.StatusBadGateway},
		{name: "versioned target", masterKey: true, targetBucket: "dst", wantStatus: http.StatusCreated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			if tt.masterKey {
				enableAdminMasterKey(t)
			}
			endpoint, key := startS3Target(t)
			createBuckets(t, map[string]bool{"src": true, "dst": true, "plain": false})

			resp := s.do(t, http.MethodPost, "/admin/buckets/src/remote-targets", remoteTargetBody(t, endpoint, tt.targetBucket, key), "application/json")
			defer resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				raw, _ := io.ReadAll(resp.Body)
				t.Fatalf("status=%d want %d: %s", resp.StatusCode, tt.wantStatus, raw)
			}
		})
	}
}

func TestAdminRemoteTargetLifecycleHidesSecret(t *testing.T) {
	s := newTestServer(t)
	enableAdminMasterKey(t)
	endpoint, key := startS3Target(t)
	createBuckets(t, map[string]bool{"src": true, "dst": true})

	resp := s.do(t, http.MethodPost, "/admin/buckets/src/remote-targets", remoteTargetBody(t, endpoint, "dst", key), "application/json")
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add: %d %s", resp.StatusCode, raw)
	}

	var added struct {
		ID  string `json:"id"`
		ARN string `json:"arn"`
	}
	if err := json.Unmarshal(raw, &added); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if added.ARN != "arn:hangar:replication::"+added.ID+":dst" {
		t.Fatalf("arn=%q", added.ARN)
	}

	resp = s.do(t, http.MethodGet, "/admin/buckets/src/remote-targets", nil, "")
	listed, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	for name, body := range map[string][]byte{"add": raw, "list": listed} {
		if strings.Contains(string(body), key.SecretKey) || strings.Contains(string(body), "secret") {
			t.Fatalf("%s response exposes the secret: %s", name, body)
		}
	}
	if !strings.Contains(string(listed), added.ID) {
		t.Fatalf("list misses the target: %s", listed)
	}

	resp = s.do(t, http.MethodDelete, "/admin/buckets/src/remote-targets/"+added.ID, nil, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove: %d", resp.StatusCode)
	}
}

func TestAdminRemoteTargetCheckDoesNotRaceServerShutdown(t *testing.T) {
	s := newTestServer(t)
	enableAdminMasterKey(t)
	endpoint, key := startS3Target(t)
	createBuckets(t, map[string]bool{"src": true, "plain": false})

	for range 50 {
		app := Router()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		serveErr := make(chan error, 1)
		go func() { serveErr <- app.Listener(ln) }()

		req, err := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/admin/buckets/src/remote-targets", remoteTargetBody(t, endpoint, "plain", key))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatalf("add target: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d want %d", resp.StatusCode, http.StatusBadRequest)
		}

		if err := app.ShutdownWithTimeout(5 * time.Second); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
		<-serveErr
	}
}
