package s3

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/valyala/fasthttp"
)

var benchPutHeaders = map[string]string{
	"Host":                         "bench.s3.local",
	"Authorization":                "AWS4-HMAC-SHA256 Credential=AKIA/20261127/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=deadbeef",
	"X-Amz-Date":                   "20261127T120000Z",
	"X-Amz-Content-Sha256":         "UNSIGNED-PAYLOAD",
	"Content-Type":                 "application/octet-stream",
	"Content-Length":               "1048576",
	"User-Agent":                   "aws-sdk-go-v2/1.30.0 os/linux lang/go#1.23 md/GOOS#linux",
	"Amz-Sdk-Invocation-Id":        "3f0d3a9e-8a9c-4b6f-9f3b-2b9b2c1d0e11",
	"Amz-Sdk-Request":              "attempt=1; max=3",
	"Accept-Encoding":              "identity",
	"X-Amz-Checksum-Crc32":         "AAAAAA==",
	"X-Amz-Sdk-Checksum-Algorithm": "CRC32",
	"X-Amz-Meta-Owner":             "ops",
	"X-Amz-Meta-Project":           "hangar",
}

func BenchmarkObjectHeadersFromRequest(b *testing.B) {
	app, ctx := newTestCtx(benchPutHeaders)
	defer app.ReleaseCtx(ctx)

	b.ReportAllocs()
	for b.Loop() {
		if _, err := objectHeadersFromRequest(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteStoredObjectHeaders(b *testing.B) {
	app, ctx := newTestCtx(nil)
	defer app.ReleaseCtx(ctx)

	h := storage.ObjectHeaders{
		ContentDisposition: `attachment; filename="report.csv"`,
		ContentLanguage:    "fr-FR",
		UserMetadata:       map[string]string{"owner": "ops"},
	}

	b.ReportAllocs()
	for b.Loop() {
		writeStoredObjectHeaders(ctx, h)
	}
}

func BenchmarkApplyResponseOverrides(b *testing.B) {
	cases := []struct {
		name  string
		query string
	}{
		{name: "none", query: ""},
		{name: "two", query: "response-content-type=text%2Fplain&response-cache-control=no-cache"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			app, ctx := newTestCtx(nil)
			defer app.ReleaseCtx(ctx)
			ctx.Request().URI().SetQueryString(tc.query)

			b.ReportAllocs()
			for b.Loop() {
				applyResponseOverrides(ctx)
			}
		})
	}
}

func TestObjectHeadersFromRequestMatchesFieldMap(t *testing.T) {
	oversized := strings.Repeat("v", maxUserMetadataBytes)

	tests := []struct {
		name    string
		headers [][2]string
	}{
		{name: "none", headers: nil},
		{name: "stored fields", headers: [][2]string{{"Cache-Control", "no-cache"}, {"Content-Disposition", "inline"}, {"Content-Language", "fr"}, {"Expires", "Wed, 21 Oct 2037 07:28:00 GMT"}}},
		{name: "aws-chunked stripped", headers: [][2]string{{"Content-Encoding", "aws-chunked, gzip"}}},
		{name: "mixed case metadata", headers: [][2]string{{"X-AMZ-META-Owner", "ops"}, {"x-amz-meta-PROJECT", "hangar"}}},
		{name: "empty metadata name ignored", headers: [][2]string{{"x-amz-meta-", "nothing"}}},
		{name: "duplicate keeps last", headers: [][2]string{{"x-amz-meta-a", "first"}, {"X-Amz-Meta-A", "second"}, {"Cache-Control", "a"}, {"Cache-Control", "b"}}},
		{name: "metadata too large", headers: [][2]string{{"x-amz-meta-big", oversized}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New()
			fctx := &fasthttp.RequestCtx{}
			for _, kv := range tt.headers {
				fctx.Request.Header.Add(kv[0], kv[1])
			}
			ctx := app.AcquireCtx(fctx)
			defer app.ReleaseCtx(ctx)

			fields := map[string]string{}
			for k, v := range fctx.Request.Header.All() {
				fields[strings.ToLower(string(k))] = string(v)
			}
			want, wantErr := objectHeadersFromFields(fields)

			got, gotErr := objectHeadersFromRequest(ctx)
			if (gotErr == nil) != (wantErr == nil) || (gotErr != nil && gotErr.Error() != wantErr.Error()) {
				t.Fatalf("err=%v want %v", gotErr, wantErr)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v want %+v", got, want)
			}
		})
	}
}

func TestApplyResponseOverrides(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  map[string]string
	}{
		{name: "no query keeps headers", query: "", want: map[string]string{"Content-Type": "application/octet-stream"}},
		{name: "unrelated query keeps headers", query: "versionId=abc", want: map[string]string{"Content-Type": "application/octet-stream"}},
		{name: "overrides applied", query: "response-content-type=text%2Fplain&response-expires=never", want: map[string]string{"Content-Type": "text/plain", "Expires": "never"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, ctx := newTestCtx(nil)
			defer app.ReleaseCtx(ctx)
			ctx.Request().URI().SetQueryString(tt.query)
			ctx.Set("Content-Type", "application/octet-stream")

			applyResponseOverrides(ctx)

			for k, v := range tt.want {
				if got := string(ctx.Response().Header.Peek(k)); got != v {
					t.Fatalf("%s=%q want %q", k, got, v)
				}
			}
		})
	}
}

func TestWriteStoredObjectHeadersSkipsEmpty(t *testing.T) {
	app, ctx := newTestCtx(nil)
	defer app.ReleaseCtx(ctx)

	writeStoredObjectHeaders(ctx, storage.ObjectHeaders{ContentLanguage: "fr", UserMetadata: map[string]string{"owner": "ops"}})

	want := map[string]string{"Content-Language": "fr", "X-Amz-Meta-Owner": "ops", "Content-Disposition": "", "Content-Encoding": "", "Expires": ""}
	for k, v := range want {
		if got := string(ctx.Response().Header.Peek(k)); got != v {
			t.Fatalf("%s=%q want %q", k, got, v)
		}
	}
}
