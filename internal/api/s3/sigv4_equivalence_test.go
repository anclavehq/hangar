package s3

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

func legacyURIEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)
		case c == '-' || c == '_' || c == '.' || c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func legacyCanonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}

	type kv struct{ k, v string }
	var items []kv
	for _, p := range strings.Split(raw, "&") {
		if p == "" {
			continue
		}

		k, v, _ := strings.Cut(p, "=")
		kd, err := url.QueryUnescape(k)
		if err != nil {
			kd = k
		}
		vd, err := url.QueryUnescape(v)
		if err != nil {
			vd = v
		}
		items = append(items, kv{legacyURIEncode(kd, true), legacyURIEncode(vd, true)})
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].k == items[j].k {
			return items[i].v < items[j].v
		}
		return items[i].k < items[j].k
	})

	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.k + "=" + it.v
	}
	return strings.Join(out, "&")
}

func TestURIEncodeMatchesLegacy(t *testing.T) {
	inputs := []string{"", "plain", "a b", "/x/y z/", "été/naïve", "100%", "a+b=c&d", "~-_.", "\x00\x7f\xff", "photos/2026/(copy) #1.jpg"}

	for _, in := range inputs {
		for _, encodeSlash := range []bool{false, true} {
			if got, want := uriEncode(in, encodeSlash), legacyURIEncode(in, encodeSlash); got != want {
				t.Errorf("uriEncode(%q, %v) = %q, want %q", in, encodeSlash, got, want)
			}
		}
	}
}

func TestCanonicalQueryMatchesLegacy(t *testing.T) {
	inputs := []string{
		"",
		"&&",
		"b=2&a=1&a=0",
		"key=a+b&key=a%20b",
		"bad=%zz&ok=1",
		"semi;colon=1&x=2",
		"versionId=3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY&uploads",
		"response-content-disposition=attachment%3B%20filename%3D%22r%C3%A9sum%C3%A9.pdf%22",
		strings.Repeat("p=1&", 40) + "z=9",
	}

	for _, in := range inputs {
		if got, want := canonicalQuery(in), legacyCanonicalQuery(in); got != want {
			t.Errorf("canonicalQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQueryFirstMatchesParseQuery(t *testing.T) {
	inputs := []string{
		"X-Amz-Signature=abc",
		"X-Amz-Signature=&X-Amz-Signature=second",
		"X-Amz-Signature=a;b&X-Amz-Signature=c",
		"X-Amz-Signature=%zz&X-Amz-Signature=ok",
		"X%2DAmz%2DSignature=encoded",
		"X-Amz-Credential=AKID%2F20261127%2Fus-east-1%2Fs3%2Faws4_request",
		"other=1",
	}

	for _, in := range inputs {
		q, _ := url.ParseQuery(in)
		for _, name := range []string{"X-Amz-Signature", "X-Amz-Credential"} {
			if got, want := queryFirst(in, name), q.Get(name); got != want {
				t.Errorf("queryFirst(%q, %q) = %q, want %q", in, name, got, want)
			}
		}
	}
}

func TestFasthttpHeaderSourceMatchesHTTPHeader(t *testing.T) {
	app := fiber.New()

	type header struct{ name, value string }
	tests := []struct {
		name    string
		host    string
		headers []header
		signed  []string
		wantErr bool
	}{
		{
			name:    "duplicate values joined",
			host:    "s3.local",
			headers: []header{{"X-Amz-Meta-Tag", "a"}, {"x-amz-meta-tag", " b  c "}, {"X-Amz-Date", "20261127T120000Z"}},
			signed:  []string{"host", "x-amz-date", "x-amz-meta-tag"},
		},
		{
			name:    "mixed case and tabs",
			host:    "bucket.s3.local:9000",
			headers: []header{{"Content-Type", "text/plain;\t charset=utf-8"}, {"X-Amz-Date", "20261127T120000Z"}},
			signed:  []string{"Host", " content-type", "X-Amz-Date"},
		},
		{
			name:    "missing signed header",
			host:    "s3.local",
			headers: []header{{"X-Amz-Date", "20261127T120000Z"}},
			signed:  []string{"host", "x-amz-meta-absent"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fctx := &fasthttp.RequestCtx{}
			fctx.Request.Header.SetMethod(http.MethodGet)
			fctx.Request.SetRequestURI("/b/k?list-type=2&prefix=a%20b")
			fctx.Request.Header.SetHost(tt.host)

			hh := http.Header{}
			hh.Set("Host", tt.host)
			for _, h := range tt.headers {
				fctx.Request.Header.Add(h.name, h.value)
				hh.Add(h.name, h.value)
			}

			c := app.AcquireCtx(fctx)
			defer app.ReleaseCtx(c)

			fastReq := adaptRequest(c)
			httpReq := &Request{Method: fastReq.Method, Path: fastReq.Path, RawQuery: fastReq.RawQuery, Headers: hh}

			gotCR, gotSigned, gotErr := CanonicalRequest(fastReq, tt.signed, emptyStringSHA256)
			wantCR, wantSigned, wantErr := CanonicalRequest(httpReq, tt.signed, emptyStringSHA256)

			if tt.wantErr {
				if !errors.Is(gotErr, ErrSigV4Malformed) || !errors.Is(wantErr, ErrSigV4Malformed) {
					t.Fatalf("errors = %v / %v, want ErrSigV4Malformed", gotErr, wantErr)
				}
				return
			}
			if gotErr != nil || wantErr != nil {
				t.Fatalf("errors = %v / %v", gotErr, wantErr)
			}
			if gotCR != wantCR || gotSigned != wantSigned {
				t.Fatalf("fasthttp canonical request\n%s\n%s\nwant\n%s\n%s", gotCR, gotSigned, wantCR, wantSigned)
			}
		})
	}
}

func TestVerifyRejectsUnsignedAmzHeaderFromFasthttp(t *testing.T) {
	app := fiber.New()
	fctx := benchHeaderRequest(t)
	fctx.Request.Header.Add("X-Amz-Meta-Injected", "1")
	fctx.Request.Header.Add("x-amz-meta-injected", "2")

	_, err := verifyFiberRequest(app, fctx)
	if !errors.Is(err, ErrSigV4UnsignedHeaders) {
		t.Fatalf("err = %v, want ErrSigV4UnsignedHeaders", err)
	}
	if !strings.HasSuffix(err.Error(), ": x-amz-meta-injected") {
		t.Fatalf("err = %v, want a single deduplicated header name", err)
	}
}
