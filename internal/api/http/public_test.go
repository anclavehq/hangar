package http

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func (s *testServer) bucketPublic(t *testing.T, name string) bool {
	t.Helper()
	resp := s.do(t, http.MethodGet, "/admin/buckets/"+name, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get bucket %s status=%d", name, resp.StatusCode)
	}
	var info struct {
		Public bool `json:"public"`
	}
	if err := json.Unmarshal(readBody(t, resp), &info); err != nil {
		t.Fatalf("decode bucket %s: %v", name, err)
	}
	return info.Public
}

func TestCreateBucketPublicFlag(t *testing.T) {
	s := newTestServer(t)

	resp := s.do(t, http.MethodPut, "/admin/buckets/pubc", strings.NewReader(`{"public":true}`), "application/json")
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status=%d", resp.StatusCode)
	}

	if !s.bucketPublic(t, "pubc") {
		t.Fatal("bucket created with public=true is not public")
	}
}

func TestUpdateBucketPublicToggle(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "pubt")

	for _, public := range []bool{true, false} {
		body, _ := json.Marshal(map[string]any{"public": public})
		resp := s.do(t, http.MethodPut, "/admin/buckets/pubt/public", strings.NewReader(string(body)), "application/json")
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("toggle public=%v status=%d", public, resp.StatusCode)
		}

		if got := s.bucketPublic(t, "pubt"); got != public {
			t.Fatalf("public=%v after toggle to %v", got, public)
		}
	}
}
