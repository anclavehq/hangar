package http

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestTokenAdminEndpoints(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "tokb")

	body, _ := json.Marshal(map[string]any{"permissions": []string{"read", "write"}})
	resp := s.do(t, http.MethodPost, "/admin/buckets/tokb/tokens", bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create token status=%d body=%s", resp.StatusCode, string(b))
	}
	var created struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	if err := json.Unmarshal(readBody(t, resp), &created); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if created.Token == "" || created.ID == "" {
		t.Fatalf("missing token/id")
	}

	resp = s.do(t, http.MethodGet, "/admin/buckets/tokb/tokens", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status=%d", resp.StatusCode)
	}
	var out struct {
		Count  int `json:"count"`
		Tokens []struct {
			ID string `json:"id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if out.Count != 1 || out.Tokens[0].ID != created.ID {
		t.Fatalf("list mismatch: %+v", out)
	}

	resp = s.do(t, http.MethodDelete, "/admin/buckets/tokb/tokens/"+created.ID, nil, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status=%d want=204", resp.StatusCode)
	}

	resp = s.do(t, http.MethodDelete, "/admin/buckets/tokb/tokens/"+created.ID, nil, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second delete status=%d want=404", resp.StatusCode)
	}
}
