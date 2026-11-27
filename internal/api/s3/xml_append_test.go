package s3

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

const awkwardXMLText = "a&b<c>d\"e'f\tg\nh\ri\x00j\x1fk\x7fl\xffm\xed\xa0\x80n�o\U0001F600p￾q"

func encodeXMLReflect(tb testing.TB, v any) []byte {
	tb.Helper()

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	if err := xml.NewEncoder(&buf).Encode(v); err != nil {
		tb.Fatalf("encode %T: %v", v, err)
	}
	return buf.Bytes()
}

func encodeXMLAppend(v xmlAppender) []byte {
	return v.appendXML([]byte(xml.Header))
}

func sampleContents(n int, key string) []Contents {
	out := make([]Contents, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Contents{
			Key:          fmt.Sprintf("%s/%04d.bin", key, i),
			LastModified: "2026-11-27T10:11:12.345Z",
			ETag:         `"9b2cf535f27731c974343645a3985328"`,
			Size:         int64(i) * 1024,
			StorageClass: "STANDARD",
		})
	}
	return out
}

func xmlGoldenCases() []struct {
	name  string
	value xmlAppender
} {
	return []struct {
		name  string
		value xmlAppender
	}{
		{name: "v2 empty", value: ListBucketResultV2{Xmlns: xmlNamespace, Name: "b", MaxKeys: 1000}},
		{name: "v2 zero value", value: ListBucketResultV2{}},
		{name: "v2 delimiter and prefixes", value: ListBucketResultV2{
			Xmlns:          xmlNamespace,
			Name:           "bucket",
			Prefix:         "photos/",
			Delimiter:      "/",
			KeyCount:       3,
			MaxKeys:        1000,
			Contents:       sampleContents(1, "photos"),
			CommonPrefixes: []CommonPrefix{{Prefix: "photos/2025/"}, {Prefix: "photos/2026/"}},
		}},
		{name: "v2 truncated with tokens", value: ListBucketResultV2{
			Xmlns:                 xmlNamespace,
			Name:                  "bucket",
			KeyCount:              2,
			MaxKeys:               2,
			IsTruncated:           true,
			ContinuationToken:     "dG9rZW4=",
			NextContinuationToken: "bmV4dA==",
			StartAfter:            "a",
			Contents:              sampleContents(2, "k"),
		}},
		{name: "v2 encoding-type url", value: ListBucketResultV2{
			Xmlns:          xmlNamespace,
			Name:           "bucket",
			Prefix:         encodeListValue("url", "dir with space/"),
			Delimiter:      encodeListValue("url", "/"),
			StartAfter:     encodeListValue("url", "a&b"),
			EncodingType:   "url",
			MaxKeys:        10,
			Contents:       []Contents{{Key: encodeListValue("url", "dir with space/é&<>.txt"), Size: 1}},
			CommonPrefixes: []CommonPrefix{{Prefix: encodeListValue("url", "dir with space/sub+dir/")}},
		}},
		{name: "v2 special characters", value: ListBucketResultV2{
			Xmlns:                 xmlNamespace,
			Name:                  awkwardXMLText,
			Prefix:                awkwardXMLText,
			Delimiter:             awkwardXMLText,
			ContinuationToken:     awkwardXMLText,
			NextContinuationToken: awkwardXMLText,
			StartAfter:            awkwardXMLText,
			Contents:              []Contents{{Key: awkwardXMLText, ETag: awkwardXMLText, LastModified: awkwardXMLText, StorageClass: awkwardXMLText, Size: -1}},
			CommonPrefixes:        []CommonPrefix{{Prefix: awkwardXMLText}, {}},
		}},
		{name: "v1 empty", value: ListBucketResultV1{Xmlns: xmlNamespace, Name: "b", MaxKeys: 1000}},
		{name: "v1 truncated with next marker", value: ListBucketResultV1{
			Xmlns:          xmlNamespace,
			Name:           "bucket",
			Prefix:         "p/",
			Marker:         "p/a",
			NextMarker:     "p/z",
			MaxKeys:        2,
			Delimiter:      "/",
			IsTruncated:    true,
			Contents:       sampleContents(2, "p"),
			CommonPrefixes: []CommonPrefix{{Prefix: "p/sub/"}},
		}},
		{name: "v1 encoding-type url", value: ListBucketResultV1{
			Xmlns:        xmlNamespace,
			Name:         "bucket",
			Marker:       encodeListValue("url", "m a&rk"),
			EncodingType: "url",
			Contents:     []Contents{{Key: encodeListValue("url", "x y\nz")}},
		}},
		{name: "v1 special characters", value: ListBucketResultV1{
			Xmlns:          awkwardXMLText,
			Name:           awkwardXMLText,
			Prefix:         awkwardXMLText,
			Marker:         awkwardXMLText,
			NextMarker:     awkwardXMLText,
			Delimiter:      awkwardXMLText,
			Contents:       []Contents{{Key: awkwardXMLText}},
			CommonPrefixes: []CommonPrefix{{Prefix: awkwardXMLText}},
		}},
		{name: "error minimal", value: ErrorXML{Code: "NoSuchKey", Message: "The specified key does not exist."}},
		{name: "error zero value", value: ErrorXML{}},
		{name: "error full", value: ErrorXML{Code: "NoSuchKey", Message: "missing", Resource: "/b/k", RequestID: "17A2B3C4D5E6F708", BucketName: "b", Key: "k"}},
		{name: "error special characters", value: ErrorXML{Code: awkwardXMLText, Message: awkwardXMLText, Resource: awkwardXMLText, RequestID: awkwardXMLText, BucketName: awkwardXMLText, Key: awkwardXMLText}},
	}
}

func TestXMLAppendMatchesEncodingXML(t *testing.T) {
	for _, tt := range xmlGoldenCases() {
		t.Run(tt.name, func(t *testing.T) {
			want := encodeXMLReflect(t, tt.value)
			got := encodeXMLAppend(tt.value)
			if !bytes.Equal(got, want) {
				t.Fatalf("mismatch\n got=%q\nwant=%q", got, want)
			}
		})
	}
}

func TestAppendXMLEscapedMatchesEscapeText(t *testing.T) {
	inputs := []string{"", "plain", awkwardXMLText, "\xff", "\xc3", "é", " ", "\U0010FFFF", "\x00\x01\x02", "&&&", "a�b"}
	for _, in := range inputs {
		t.Run(fmt.Sprintf("%q", in), func(t *testing.T) {
			var want bytes.Buffer
			if err := xml.EscapeText(&want, []byte(in)); err != nil {
				t.Fatalf("escape: %v", err)
			}
			if got := appendXMLEscaped(nil, in); !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("got=%q want=%q", got, want.Bytes())
			}
		})
	}
}

func TestWriteXMLUsesAppendEncoder(t *testing.T) {
	for _, tt := range xmlGoldenCases() {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error { return writeXML(c, fiber.StatusOK, tt.value) })

			resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)

			if ct := resp.Header.Get(fiber.HeaderContentType); ct != xmlContentType {
				t.Fatalf("content-type=%q", ct)
			}
			if want := encodeXMLReflect(t, tt.value); !bytes.Equal(body, want) {
				t.Fatalf("mismatch\n got=%q\nwant=%q", body, want)
			}
		})
	}
}

func BenchmarkListObjectsV2XML(b *testing.B) {
	out := ListBucketResultV2{
		Xmlns:    xmlNamespace,
		Name:     "bench-bucket",
		KeyCount: 1000,
		MaxKeys:  1000,
		Contents: sampleContents(1000, "datasets/2026/train"),
	}

	b.Run("encoding-xml", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			encodeXMLReflect(b, out)
		}
	})

	b.Run("append", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			bp := acquireXMLBuffer()
			*bp = out.appendXML(append(*bp, xml.Header...))
			releaseXMLBuffer(bp)
		}
	})
}

func BenchmarkErrorXML(b *testing.B) {
	out := ErrorXML{Code: "NoSuchKey", Message: "The specified key does not exist.", Resource: "/bucket/some/key.txt", RequestID: "17A2B3C4D5E6F708"}

	b.Run("encoding-xml", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			encodeXMLReflect(b, out)
		}
	})

	b.Run("append", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			bp := acquireXMLBuffer()
			*bp = out.appendXML(append(*bp, xml.Header...))
			releaseXMLBuffer(bp)
		}
	})
}
