package s3

import (
	"io"
	"net/http"
	"testing"
)

func TestS3WriteResponsesHaveEmptyBody(t *testing.T) {
	s := newS3TestServer(t)

	requests := []struct {
		name   string
		method string
		path   string
		query  string
		body   []byte
	}{
		{name: "CreateBucket", method: http.MethodPut, path: "/emptybody"},
		{name: "PutObject", method: http.MethodPut, path: "/emptybody/key", body: []byte("payload")},
		{name: "PutBucketVersioning", method: http.MethodPut, path: "/emptybody", query: "versioning=",
			body: []byte(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`)},
	}

	for _, request := range requests {
		t.Run(request.name, func(t *testing.T) {
			resp := s.do(t, request.method, request.path, request.query, request.body)
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()

			if err != nil {
				t.Fatalf("read body: %v", err)
			}

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d want=200", resp.StatusCode)
			}

			if len(body) != 0 {
				t.Fatalf("body=%q want empty", body)
			}
		})
	}
}
