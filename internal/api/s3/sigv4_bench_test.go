package s3

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

const (
	benchAccessKey = "AKIDBENCH"
	benchSecret    = "benchsecretbenchsecretbenchsecret"
	benchHost      = "s3.example.test:9000"
	benchRegion    = "us-east-1"
)

var benchNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func benchLookup(string) (string, error) {
	return benchSecret, nil
}

func benchHeaderRequest(tb testing.TB) *fasthttp.RequestCtx {
	tb.Helper()

	amzDate := benchNow.Format("20060102T150405Z")
	date := amzDate[:8]

	headers := http.Header{}
	headers.Set("Host", benchHost)
	headers.Set("Content-Type", "application/octet-stream")
	headers.Set("Content-Md5", "1B2M2Y8AsgTpgAmY7PhCfg==")
	headers.Set("X-Amz-Date", amzDate)
	headers.Set("X-Amz-Content-Sha256", emptyStringSHA256)
	headers.Set("X-Amz-Meta-Owner", "bench  team")
	headers.Set("X-Amz-Meta-Project", "hangar")
	headers.Set("X-Amz-Meta-Trace-Id", "0123456789abcdef")
	headers.Set("X-Amz-Storage-Class", "STANDARD")
	headers.Set("X-Amz-Tagging", "env=bench&tier=hot")
	headers.Set("X-Amz-Server-Side-Encryption", "AES256")

	signed := []string{
		"content-md5", "content-type", "host", "x-amz-content-sha256", "x-amz-date",
		"x-amz-meta-owner", "x-amz-meta-project", "x-amz-meta-trace-id",
		"x-amz-server-side-encryption", "x-amz-storage-class", "x-amz-tagging",
	}

	path := "/bench-bucket/dir/sub dir/object (1).bin"
	sigReq := &Request{Method: http.MethodPut, Path: path, Headers: headers}
	cr, joined, err := CanonicalRequest(sigReq, signed, emptyStringSHA256)
	if err != nil {
		tb.Fatalf("canonical request: %v", err)
	}

	sts := StringToSign(amzDate, date, benchRegion, "s3", sha256Hex(cr))
	sig := Sign(sts, DeriveSigningKey(benchSecret, date, benchRegion, "s3"))

	fctx := &fasthttp.RequestCtx{}
	fctx.Request.Header.SetMethod(http.MethodPut)
	fctx.Request.SetRequestURI("/bench-bucket/dir/sub%20dir/object%20%281%29.bin")
	for name, values := range headers {
		for _, v := range values {
			fctx.Request.Header.Add(name, v)
		}
	}
	fctx.Request.Header.Set("User-Agent", "aws-sdk-go-v2/1.30.0 os/linux lang/go#1.23")
	fctx.Request.Header.Set("Accept-Encoding", "identity")
	fctx.Request.Header.Set("Amz-Sdk-Invocation-Id", "5b8e7f2c-0f6b-4d1e-9d5c-1a2b3c4d5e6f")
	fctx.Request.Header.Set("Amz-Sdk-Request", "attempt=1; max=3")
	fctx.Request.Header.Set("Authorization", signingAlgorithm+" Credential="+benchAccessKey+"/"+date+"/"+benchRegion+"/s3/aws4_request, SignedHeaders="+joined+", Signature="+sig)

	return fctx
}

func benchPresignedRequest(tb testing.TB) *fasthttp.RequestCtx {
	tb.Helper()

	amzDate := benchNow.Format("20060102T150405Z")
	date := amzDate[:8]

	q := url.Values{}
	q.Set("X-Amz-Algorithm", signingAlgorithm)
	q.Set("X-Amz-Credential", benchAccessKey+"/"+date+"/"+benchRegion+"/s3/aws4_request")
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", "900")
	q.Set("X-Amz-SignedHeaders", "host")
	q.Set("response-content-disposition", `attachment; filename="report 2026.pdf"`)
	q.Set("versionId", "3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY")

	path := "/bench-bucket/reports/report 2026.pdf"
	sigReq := &Request{Method: http.MethodGet, Path: path, RawQuery: q.Encode(), Headers: http.Header{}}
	sigReq.Headers.Set("Host", benchHost)
	cr, _, err := CanonicalRequest(sigReq, []string{"host"}, PayloadUnsigned)
	if err != nil {
		tb.Fatalf("canonical request: %v", err)
	}

	sts := StringToSign(amzDate, date, benchRegion, "s3", sha256Hex(cr))
	q.Set("X-Amz-Signature", Sign(sts, DeriveSigningKey(benchSecret, date, benchRegion, "s3")))

	fctx := &fasthttp.RequestCtx{}
	fctx.Request.Header.SetMethod(http.MethodGet)
	fctx.Request.SetRequestURI("/bench-bucket/reports/report%202026.pdf?" + q.Encode())
	fctx.Request.Header.Set("Host", benchHost)
	fctx.Request.Header.Set("User-Agent", "curl/8.5.0")
	fctx.Request.Header.Set("Accept", "*/*")

	return fctx
}

func verifyFiberRequest(app *fiber.App, fctx *fasthttp.RequestCtx) (*AuthHeader, error) {
	c := app.AcquireCtx(fctx)
	defer app.ReleaseCtx(c)

	return Verify(adaptRequest(c), benchLookup, benchNow)
}

func TestVerifyFiberRequestFixtures(t *testing.T) {
	app := fiber.New()

	tests := []struct {
		name  string
		build func(testing.TB) *fasthttp.RequestCtx
	}{
		{name: "header auth", build: benchHeaderRequest},
		{name: "presigned query", build: benchPresignedRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ah, err := verifyFiberRequest(app, tt.build(t))
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if ah.AccessKeyID != benchAccessKey {
				t.Fatalf("access key = %q", ah.AccessKeyID)
			}
		})
	}
}

func BenchmarkVerifyHeaderAuth(b *testing.B) {
	app := fiber.New()
	fctx := benchHeaderRequest(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := verifyFiberRequest(app, fctx); err != nil {
			b.Fatalf("verify: %v", err)
		}
	}
}

func BenchmarkVerifyPresigned(b *testing.B) {
	app := fiber.New()
	fctx := benchPresignedRequest(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := verifyFiberRequest(app, fctx); err != nil {
			b.Fatalf("verify: %v", err)
		}
	}
}

func BenchmarkURIEncode(b *testing.B) {
	key := strings.Repeat("photos/2026/été (copy) #1+résumé.jpg", 2)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = uriEncode(key, false)
	}
}
