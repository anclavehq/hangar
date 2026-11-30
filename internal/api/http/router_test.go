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

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/testutil"
)

type testServer struct {
	app    *fiber.App
	client *http.Client
	url    string
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	testutil.SetupServer(t)
	app := Router()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- app.Listener(ln)
	}()

	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(5 * time.Second)
		<-serveErr
	})

	return &testServer{
		app:    app,
		client: &http.Client{Timeout: 10 * time.Second},
		url:    "http://" + ln.Addr().String(),
	}
}

func (s *testServer) do(t *testing.T, method, path string, body io.Reader, contentType string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, s.url+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	return resp
}

func (s *testServer) createBucket(t *testing.T, name string) {
	t.Helper()
	resp := s.do(t, http.MethodPut, "/admin/buckets/"+name, nil, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create bucket %s: status=%d body=%s", name, resp.StatusCode, string(b))
	}
}

func (s *testServer) enableVersioning(t *testing.T, bucket string) {
	t.Helper()
	resp := s.do(t, http.MethodPut, "/admin/buckets/"+bucket+"/versioning", strings.NewReader(`{"enabled":true}`), "application/json")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("enable versioning on %s: status=%d body=%s", bucket, resp.StatusCode, string(b))
	}
}

func (s *testServer) createToken(t *testing.T, bucket string, perms []string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"permissions": perms})
	resp := s.do(t, http.MethodPost, "/admin/buckets/"+bucket+"/tokens", bytes.NewReader(body), "application/json")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("createToken status=%d body=%s", resp.StatusCode, string(b))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatalf("token unmarshal: %v", err)
	}
	return out.Token
}

func (s *testServer) doAuth(t *testing.T, method, path, token string, body io.Reader, contentType string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, s.url+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	resp.Body.Close()
	return b
}

func TestStatus(t *testing.T) {
	s := newTestServer(t)
	resp := s.do(t, http.MethodGet, "/status", nil, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d want 200", resp.StatusCode)
	}
}

func TestAdminBucketCRUD(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		setup      func(s *testServer)
		wantStatus int
	}{
		{
			name:       "create new bucket",
			method:     http.MethodPut,
			path:       "/admin/buckets/mybucket",
			wantStatus: http.StatusCreated,
		},
		{
			name:       "create reserved bucket admin",
			method:     http.MethodPut,
			path:       "/admin/buckets/admin",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "create reserved bucket status",
			method:     http.MethodPut,
			path:       "/admin/buckets/status",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "create invalid bucket name uppercase",
			method:     http.MethodPut,
			path:       "/admin/buckets/MyBucket",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "create bucket name too short",
			method:     http.MethodPut,
			path:       "/admin/buckets/ab",
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "create duplicate bucket",
			setup: func(s *testServer) {
				s.createBucket(t, "duplicate")
			},
			method:     http.MethodPut,
			path:       "/admin/buckets/duplicate",
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "get existing bucket",
			setup: func(s *testServer) {
				s.createBucket(t, "getme")
			},
			method:     http.MethodGet,
			path:       "/admin/buckets/getme",
			wantStatus: http.StatusOK,
		},
		{
			name:       "get missing bucket",
			method:     http.MethodGet,
			path:       "/admin/buckets/nopebucket",
			wantStatus: http.StatusNotFound,
		},
		{
			name: "delete empty bucket",
			setup: func(s *testServer) {
				s.createBucket(t, "todelete")
			},
			method:     http.MethodDelete,
			path:       "/admin/buckets/todelete",
			wantStatus: http.StatusOK,
		},
		{
			name:       "delete missing bucket",
			method:     http.MethodDelete,
			path:       "/admin/buckets/ghostbucket",
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			if tt.setup != nil {
				tt.setup(s)
			}
			resp := s.do(t, tt.method, tt.path, nil, "")
			defer resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tt.wantStatus, string(b))
			}
		})
	}
}

func TestListBucketsEmpty(t *testing.T) {
	s := newTestServer(t)

	resp := s.do(t, http.MethodGet, "/admin/buckets", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d want=200", resp.StatusCode)
	}
	var out struct {
		Buckets []any `json:"buckets"`
		Count   int   `json:"count"`
	}
	if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Count != 0 {
		t.Fatalf("expected 0 buckets, got %d", out.Count)
	}
}

func TestListBucketsPopulated(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "alpha")
	s.createBucket(t, "betacat")

	resp := s.do(t, http.MethodGet, "/admin/buckets", nil, "")
	var out struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Count != 2 {
		t.Fatalf("expected 2 buckets, got %d", out.Count)
	}
}
