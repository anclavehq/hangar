package s3

import (
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
)

func TestSlashKeysAreNeverBucketRequests(t *testing.T) {
	s := newS3TestServer(t)
	seedPolicyBucket(t, s, "slashes")
	grantee := granteeKey(t)
	document := `{"Version":"2012-10-17","Statement":[` +
		`{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::slashes/*"},` +
		`{"Effect":"Allow","Principal":{"AWS":"` + grantee.AccessKeyID + `"},"Action":"s3:PutObject","Resource":"arn:aws:s3:::slashes/*"}]}`
	if status, body := statusOf(t, s.putPolicy(t, "slashes", document)); status != http.StatusNoContent {
		t.Fatalf("policy: %d %s", status, body)
	}

	for _, path := range []string{"/slashes//?versions", "/slashes///?versions", "/slashes//?location"} {
		if status, body := statusOf(t, s.anonymous(t, http.MethodGet, path, nil)); status == http.StatusOK {
			t.Errorf("anonymous GET %s answered 200: %.200s", path, body)
		}
	}

	cors := []byte(`<CORSConfiguration><CORSRule><AllowedOrigin>https://evil.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`)
	statusOf(t, s.as(t, grantee, http.MethodPut, "/slashes//", "cors=", cors))
	if status, body := statusOf(t, s.do(t, http.MethodGet, "/slashes", "cors=", nil)); status != http.StatusNotFound {
		t.Errorf("an object grant changed the bucket CORS: %d %.200s", status, body)
	}
}

func TestBucketPathAcceptsOneTrailingSlash(t *testing.T) {
	s := newS3TestServer(t)

	steps := []struct {
		method string
		query  string
		want   int
	}{
		{method: http.MethodPut, want: http.StatusOK},
		{method: http.MethodHead, want: http.StatusOK},
		{method: http.MethodGet, query: "list-type=2", want: http.StatusOK},
		{method: http.MethodDelete, want: http.StatusNoContent},
	}

	for _, step := range steps {
		if status, body := statusOf(t, s.do(t, step.method, "/trailing/", step.query, nil)); status != step.want {
			t.Fatalf("%s: status=%d body=%.200s, want %d", step.method, status, body, step.want)
		}
	}
}

func TestBucketNameOutlivesItsRequest(t *testing.T) {
	newS3TestServer(t)
	app := fiber.New(NewRouter(time.Now).Config())
	var kept []string
	app.Get("/:bucket", func(c *fiber.Ctx) error {
		kept = append(kept, c.Params("bucket"), c.Get("X-Probe"))
		return nil
	})

	for _, name := range []string{"alpha", "bravo"} {
		req, err := http.NewRequest(http.MethodGet, "/"+name, nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Host = "localhost"
		req.Header.Set("X-Probe", name)
		if _, err := app.Test(req); err != nil {
			t.Fatalf("get: %v", err)
		}
	}

	if len(kept) != 4 || kept[0] != "alpha" || kept[1] != "alpha" {
		t.Fatalf("values kept from the first request = %q, want alpha first", kept)
	}
}
