package bucket

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/anclavehq/hangar/internal/client"
)

func TestCurrentAccessBlockDecidesOnTheErrorCode(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "missing block reads as empty whatever the message", body: `{"error":"reworded: nothing configured here","code":"NoSuchPublicAccessBlock"}`},
		{name: "missing bucket is an error", body: `{"error":"bucket has no public access block configuration","code":"BucketNotFound"}`, wantErr: true},
		{name: "a 404 without a code is an error", body: `{"error":"bucket has no public access block configuration"}`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)

			c, err := client.New(client.Options{Server: server.URL, Token: "t"})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			current, err := currentAccessBlock(c, "b")

			var apiErr *client.APIError
			if tt.wantErr {
				if !errors.As(err, &apiErr) {
					t.Fatalf("err = %v, want an *APIError", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("currentAccessBlock: %v", err)
			}
			if current.BlockPublicAcls || current.IgnorePublicAcls || current.BlockPublicPolicy || current.RestrictPublicBuckets {
				t.Errorf("current = %+v, want every setting off", current)
			}
		})
	}
}
