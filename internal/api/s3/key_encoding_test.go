package s3

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

func (s *s3TestServer) signRawPath(t *testing.T, method, rawPath, query string, body []byte) *http.Request {
	t.Helper()

	decoded, err := url.PathUnescape(rawPath)
	if err != nil {
		t.Fatalf("unescape %q: %v", rawPath, err)
	}

	full := s.url + rawPath
	if query != "" {
		full += "?" + query
	}

	req, err := http.NewRequest(method, full, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new req: %v", err)
	}

	req.Header.Set("Host", s.host)
	req.Header.Set("X-Amz-Date", s.now.Format("20060102T150405Z"))
	hash := sha256.Sum256(body)
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(hash[:]))

	auth := s.authorization(method, decoded, query, req.Header)
	req.Header.Set("Authorization", auth)
	req.Header.Set(testResignAuthHeader, auth)
	req.Header.Set(testResignPathHeader, decoded)
	req.Header.Set(testResignQueryHeader, query)
	return req
}

func (s *s3TestServer) doRawPath(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", req.Method, req.URL, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

var keyEncodingCases = []struct {
	name    string
	key     string
	rawPath string
}{
	{name: "parentheses", key: "a(b)", rawPath: "a%28b%29"},
	{name: "space", key: "dir/a b.txt", rawPath: "dir/a%20b.txt"},
	{name: "plus", key: "a+b", rawPath: "a%2Bb"},
	{name: "unicode", key: "été/ü.txt", rawPath: "%C3%A9t%C3%A9/%C3%BC.txt"},
	{name: "double slash", key: "x//y", rawPath: "x//y"},
	{name: "dot segments", key: "p/./q/../r", rawPath: "p/./q/../r"},
	{name: "trailing slash", key: "folder/", rawPath: "folder/"},
	{name: "literal percent", key: "100%", rawPath: "100%25"},
}

func TestS3KeysStoredDecoded(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "keyenc"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	for _, tc := range keyEncodingCases {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte("payload-" + tc.name)
			path := "/keyenc/" + tc.rawPath

			if status, body := s.doRawPath(t, s.signRawPath(t, http.MethodPut, path, "", payload)); status != http.StatusOK {
				t.Fatalf("put status=%d body=%s", status, body)
			}

			if _, err := object.GetMetadata("keyenc", tc.key); err != nil {
				t.Fatalf("metadata for decoded key %q: %v", tc.key, err)
			}

			status, body := s.doRawPath(t, s.signRawPath(t, http.MethodGet, path, "", nil))
			if status != http.StatusOK || !bytes.Equal(body, payload) {
				t.Fatalf("get status=%d body=%q", status, body)
			}

			if status, _ := s.doRawPath(t, s.signRawPath(t, http.MethodHead, path, "", nil)); status != http.StatusOK {
				t.Fatalf("head status=%d", status)
			}

			query := "list-type=2&prefix=" + url.QueryEscape(tc.key)
			status, body = s.doRawPath(t, s.signRawPath(t, http.MethodGet, "/keyenc", query, nil))
			if status != http.StatusOK {
				t.Fatalf("list status=%d body=%s", status, body)
			}

			var out ListBucketResultV2
			if err := xml.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode list: %v", err)
			}
			if len(out.Contents) != 1 || out.Contents[0].Key != tc.key {
				t.Fatalf("list prefix %q = %+v, want exactly %q", tc.key, out.Contents, tc.key)
			}

			status, body = s.doRawPath(t, s.signRawPath(t, http.MethodGet, "/keyenc", query+"&encoding-type=url", nil))
			if status != http.StatusOK {
				t.Fatalf("encoded list status=%d body=%s", status, body)
			}

			var encoded ListBucketResultV2
			if err := xml.Unmarshal(body, &encoded); err != nil {
				t.Fatalf("decode encoded list: %v", err)
			}
			if len(encoded.Contents) != 1 {
				t.Fatalf("encoded list = %+v, want one entry", encoded.Contents)
			}
			if got, err := url.PathUnescape(encoded.Contents[0].Key); err != nil || got != tc.key {
				t.Fatalf("encoded list key %q decodes to %q (err %v), want %q", encoded.Contents[0].Key, got, err, tc.key)
			}
		})
	}
}

func TestS3CopyAndDeleteObjectsUseDecodedKeys(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "keycopy"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	for _, tc := range keyEncodingCases {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte("copy-" + tc.name)
			src := "/keycopy/src/" + tc.rawPath
			dstKey := "dst/" + tc.key

			if status, body := s.doRawPath(t, s.signRawPath(t, http.MethodPut, src, "", payload)); status != http.StatusOK {
				t.Fatalf("put status=%d body=%s", status, body)
			}

			copyReq := s.signRawPath(t, http.MethodPut, "/keycopy/dst/"+tc.rawPath, "", nil)
			copyReq.Header.Set("x-amz-copy-source", src)
			if status, body := s.doRawPath(t, copyReq); status != http.StatusOK {
				t.Fatalf("copy status=%d body=%s", status, body)
			}

			if _, err := object.GetMetadata("keycopy", dstKey); err != nil {
				t.Fatalf("copied metadata for %q: %v", dstKey, err)
			}

			del, err := xml.Marshal(DeleteRequest{Objects: []DeleteRequestObject{{Key: "src/" + tc.key}, {Key: dstKey}}})
			if err != nil {
				t.Fatalf("marshal delete: %v", err)
			}
			if status, body := s.doRawPath(t, s.signRawPath(t, http.MethodPost, "/keycopy", "delete=", del)); status != http.StatusOK {
				t.Fatalf("delete objects status=%d body=%s", status, body)
			}

			for _, key := range []string{"src/" + tc.key, dstKey} {
				if _, err := object.GetMetadata("keycopy", key); err == nil {
					t.Fatalf("key %q still present after DeleteObjects", key)
				}
			}
		})
	}
}

func TestS3LegacyEscapedKeysReadableAfterMigration(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "legacy"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	tests := []struct {
		name       string
		storedKey  string
		key        string
		rawPath    string
		listPrefix string
	}{
		{name: "parentheses", storedKey: "img%281%29.png", key: "img(1).png", rawPath: "img%281%29.png", listPrefix: "img("},
		{name: "space", storedKey: "docs/my%20file.txt", key: "docs/my file.txt", rawPath: "docs/my%20file.txt", listPrefix: "docs/my "},
		{name: "unicode", storedKey: "%C3%A9t%C3%A9.txt", key: "été.txt", rawPath: "%C3%A9t%C3%A9.txt", listPrefix: "ét"},
	}

	for _, tc := range tests {
		payload := []byte("legacy-" + tc.name)
		if _, err := object.PutObject(&object.PutObjectRequest{
			Bucket:        "legacy",
			Key:           tc.storedKey,
			Body:          bytes.NewReader(payload),
			ContentLength: int64(len(payload)),
		}); err != nil {
			t.Fatalf("seed legacy %q: %v", tc.storedKey, err)
		}
	}

	if _, err := storage.MigrateEscapedObjectKeys(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, body := s.doRawPath(t, s.signRawPath(t, http.MethodGet, "/legacy/"+tc.rawPath, "", nil))
			if status != http.StatusOK || string(body) != "legacy-"+tc.name {
				t.Fatalf("get status=%d body=%q", status, body)
			}

			query := "list-type=2&prefix=" + url.QueryEscape(tc.listPrefix)
			status, body = s.doRawPath(t, s.signRawPath(t, http.MethodGet, "/legacy", query, nil))
			if status != http.StatusOK {
				t.Fatalf("list status=%d body=%s", status, body)
			}

			var out ListBucketResultV2
			if err := xml.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode list: %v", err)
			}
			if len(out.Contents) != 1 || out.Contents[0].Key != tc.key {
				t.Fatalf("list prefix %q = %+v, want %q", tc.listPrefix, out.Contents, tc.key)
			}
		})
	}
}
