package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestKMSKeyRequests(t *testing.T) {
	tests := []struct {
		name       string
		call       func(c *Client) (string, error)
		wantMethod string
		wantPath   string
		wantBody   string
	}{
		{
			name: "create",
			call: func(c *Client) (string, error) {
				k, err := c.CreateKMSKey(CreateKMSKeyRequest{ID: "app", Description: "data"})
				if err != nil {
					return "", err
				}
				return k.ID, nil
			},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/kms/keys",
			wantBody:   `{"id":"app","description":"data"}`,
		},
		{
			name: "enable escapes the id",
			call: func(c *Client) (string, error) {
				k, err := c.EnableKMSKey("team/app")
				if err != nil {
					return "", err
				}
				return k.ID, nil
			},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/kms/keys/team%2Fapp/enable",
		},
		{
			name: "disable",
			call: func(c *Client) (string, error) {
				k, err := c.DisableKMSKey("app")
				if err != nil {
					return "", err
				}
				return k.ID, nil
			},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/kms/keys/app/disable",
		},
		{
			name: "list",
			call: func(c *Client) (string, error) {
				keys, err := c.ListKMSKeys()
				if err != nil || len(keys) != 1 {
					return "", err
				}
				return keys[0].ID, nil
			},
			wantMethod: http.MethodGet,
			wantPath:   "/admin/kms/keys",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath, gotBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				gotMethod, gotPath, gotBody = r.Method, r.URL.EscapedPath(), string(body)
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"keys":[{"id":"app","enabled":true,"created_at":1}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"app","enabled":true,"created_at":1}`))
			}))
			t.Cleanup(server.Close)

			id, err := tt.call(newTestClient(t, server.URL))
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			if id != "app" {
				t.Fatalf("id=%q want app", id)
			}
			if gotMethod != tt.wantMethod || gotPath != tt.wantPath || gotBody != tt.wantBody {
				t.Fatalf("request %s %s body=%q want %s %s body=%q", gotMethod, gotPath, gotBody, tt.wantMethod, tt.wantPath, tt.wantBody)
			}
		})
	}
}
