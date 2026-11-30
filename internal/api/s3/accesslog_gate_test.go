package s3

import (
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

func TestRequestIDFormatAndUniqueness(t *testing.T) {
	format := regexp.MustCompile(`^[0-9a-f]{16}$`)
	seen := make(map[string]struct{}, 10000)

	for i := 0; i < 10000; i++ {
		id := nextRequestID()
		if !format.MatchString(id) {
			t.Fatalf("request id %q is not 16 lowercase hex digits", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("request id %q generated twice", id)
		}
		seen[id] = struct{}{}
	}
}

func TestLoggableRequester(t *testing.T) {
	key := &auth.S3Key{AccessKeyID: "AKIDLOG"}

	tests := []struct {
		name       string
		key        *auth.S3Key
		anonymous  bool
		status     int
		wantKey    string
		wantLogged bool
	}{
		{name: "authenticated success", key: key, status: 200, wantKey: "AKIDLOG", wantLogged: true},
		{name: "authenticated error", key: key, status: 404, wantKey: "AKIDLOG", wantLogged: true},
		{name: "anonymous public read", anonymous: true, status: 200, wantLogged: true},
		{name: "anonymous denied", anonymous: true, status: 403, wantLogged: false},
		{name: "failed signature", status: 403, wantLogged: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotKey string
			var gotLogged bool

			app := fiber.New()
			app.Get("/:bucket", func(c *fiber.Ctx) error {
				if tt.key != nil {
					c.Locals("s3_key", tt.key)
				}
				if tt.anonymous {
					c.Locals("s3_anonymous", true)
				}
				c.Status(tt.status)
				gotKey, gotLogged = loggableRequester(c)
				return nil
			})

			if _, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/b", nil)); err != nil {
				t.Fatalf("request: %v", err)
			}
			if gotKey != tt.wantKey || gotLogged != tt.wantLogged {
				t.Fatalf("got (%q, %v), want (%q, %v)", gotKey, gotLogged, tt.wantKey, tt.wantLogged)
			}
		})
	}
}

func TestBucketLoggingEnabled(t *testing.T) {
	testutil.SetupServer(t)

	for _, name := range []string{"gate-src", "gate-tgt", "gate-plain", "gate-self"} {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	if err := bucket.PutLogging("gate-src", &bucket.LoggingConfig{TargetBucket: "gate-tgt"}); err != nil {
		t.Fatalf("put logging: %v", err)
	}
	if err := bucket.PutLogging("gate-self", &bucket.LoggingConfig{TargetBucket: "gate-self"}); err != nil {
		t.Fatalf("put self logging: %v", err)
	}

	tests := []struct {
		bucket string
		want   bool
	}{
		{bucket: "gate-src", want: true},
		{bucket: "gate-plain", want: false},
		{bucket: "gate-self", want: false},
		{bucket: "gate-missing", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.bucket, func(t *testing.T) {
			if got := bucketLoggingEnabled(tt.bucket); got != tt.want {
				t.Fatalf("bucketLoggingEnabled(%q)=%v, want %v", tt.bucket, got, tt.want)
			}
		})
	}
}

func BenchmarkAccessLogMiddlewareLoggingDisabled(b *testing.B) {
	testutil.SetupDB(b)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "benchlog"}); err != nil {
		b.Fatalf("seed bucket: %v", err)
	}

	key := &auth.S3Key{AccessKeyID: "AKIDBENCH"}
	app := fiber.New()
	app.Use(accessLogMiddleware)
	app.Use(objectKeyMiddleware)
	app.Get("/:bucket/*", func(c *fiber.Ctx) error {
		c.Locals("s3_key", key)
		return c.SendStatus(fiber.StatusOK)
	})
	handler := app.Handler()

	var ctx fasthttp.RequestCtx
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ctx.Request.Reset()
		ctx.Response.Reset()
		ctx.Request.Header.SetMethod(fiber.MethodGet)
		ctx.Request.SetRequestURI("/benchlog/some/key%20with%20spaces.txt")
		handler(&ctx)
	}
}
