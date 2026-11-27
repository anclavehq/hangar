package http

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/sowahq/hangar/internal/service/object"
)

func TestHTTPKeysStoredDecoded(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "httpkeys")
	tok := s.createToken(t, "httpkeys", []string{"write", "read", "delete"})

	tests := []struct {
		name    string
		key     string
		rawPath string
	}{
		{name: "parentheses", key: "a(b)", rawPath: "a%28b%29"},
		{name: "space", key: "dir/a b.txt", rawPath: "dir/a%20b.txt"},
		{name: "plus", key: "a+b", rawPath: "a+b"},
		{name: "unicode", key: "été.txt", rawPath: "%C3%A9t%C3%A9.txt"},
		{name: "literal percent", key: "100%", rawPath: "100%25"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := []byte("data-" + tt.name)
			path := "/httpkeys/" + tt.rawPath

			resp := s.doAuth(t, http.MethodPut, path, tok, bytes.NewReader(payload), "application/octet-stream")
			resp.Body.Close()
			if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
				t.Fatalf("put status=%d", resp.StatusCode)
			}

			if _, err := object.GetMetadata("httpkeys", tt.key); err != nil {
				t.Fatalf("metadata for decoded key %q: %v", tt.key, err)
			}

			resp = s.doAuth(t, http.MethodGet, path, tok, nil, "")
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !bytes.Equal(body, payload) {
				t.Fatalf("get status=%d body=%q", resp.StatusCode, body)
			}

			resp = s.doAuth(t, http.MethodDelete, path, tok, nil, "")
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("delete status=%d", resp.StatusCode)
			}
		})
	}
}
