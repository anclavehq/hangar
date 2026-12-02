package s3

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func configurationBody(root, id string) []byte {
	return []byte(`<` + root + ` xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Id>` + id + `</Id><Filter><Prefix>logs/</Prefix></Filter></` + root + `>`)
}

func TestS3BucketConfigurationsRoundTrip(t *testing.T) {
	s := newS3TestServer(t)

	for _, spec := range bucketConfigurationSpecs {
		t.Run(spec.subresource, func(t *testing.T) {
			name := "cfg-" + spec.subresource
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			for _, id := range []string{"b-second", "a-first"} {
				resp := s.do(t, http.MethodPut, "/"+name, spec.subresource+"=&id="+id, configurationBody(spec.root, id))
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("put %s: %d", id, resp.StatusCode)
				}
			}

			resp := s.do(t, http.MethodGet, "/"+name, spec.subresource+"=&id=a-first", nil)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "<"+spec.root) || !strings.Contains(string(body), "<Prefix>logs/</Prefix>") {
				t.Fatalf("get: %d body=%s", resp.StatusCode, body)
			}

			resp = s.do(t, http.MethodGet, "/"+name, spec.subresource+"=", nil)
			body, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			list := string(body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(list, "<"+spec.listRoot) || strings.Count(list, "<"+spec.root+">") != 2 {
				t.Fatalf("list: %d body=%s", resp.StatusCode, body)
			}
			if strings.Index(list, "a-first") > strings.Index(list, "b-second") {
				t.Fatalf("list is not ordered by id: %s", body)
			}

			resp = s.do(t, http.MethodDelete, "/"+name, spec.subresource+"=&id=a-first", nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("delete: %d", resp.StatusCode)
			}

			resp = s.do(t, http.MethodGet, "/"+name, spec.subresource+"=&id=a-first", nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("get after delete: %d, want 404", resp.StatusCode)
			}
		})
	}
}

func TestS3BucketConfigurationsRejectInvalidRequests(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cfgbad"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	tests := []struct {
		name     string
		query    string
		body     []byte
		wantCode string
	}{
		{name: "missing id", query: "metrics=", body: configurationBody("MetricsConfiguration", "m1"), wantCode: "InvalidArgument"},
		{name: "id mismatch", query: "metrics=&id=m2", body: configurationBody("MetricsConfiguration", "m1"), wantCode: "InvalidArgument"},
		{name: "wrong root", query: "metrics=&id=m1", body: configurationBody("InventoryConfiguration", "m1"), wantCode: "MalformedXML"},
		{name: "not xml", query: "metrics=&id=m1", body: []byte("nope"), wantCode: "MalformedXML"},
		{name: "id with a slash", query: "metrics=&id=a%2Fb", body: configurationBody("MetricsConfiguration", "a/b"), wantCode: "InvalidArgument"},
		{name: "id too long", query: "metrics=&id=" + strings.Repeat("a", 65), body: configurationBody("MetricsConfiguration", strings.Repeat("a", 65)), wantCode: "InvalidArgument"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, http.MethodPut, "/cfgbad", tt.query, tt.body)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest || errorCode(t, body) != tt.wantCode {
				t.Fatalf("status %d body %s, want 400 %s", resp.StatusCode, body, tt.wantCode)
			}
		})
	}
}

func TestBucketConfigurationsAreBounded(t *testing.T) {
	newS3TestServer(t)

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cfgfull"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	big := []byte(strings.Repeat("x", bucket.MaxConfigurationBytes))
	if err := bucket.PutConfiguration("cfgfull", bucket.ConfigurationMetrics, "one", big); err != nil {
		t.Fatalf("put at the limit: %v", err)
	}
	if err := bucket.PutConfiguration("cfgfull", bucket.ConfigurationMetrics, "two", []byte("y")); err == nil {
		t.Fatal("put beyond the byte limit succeeded")
	}
}

func TestBucketConfigurationsGoWithTheBucket(t *testing.T) {
	newS3TestServer(t)

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "cfggone"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	if err := bucket.PutConfiguration("cfggone", bucket.ConfigurationInventory, "i1", []byte("<Id>i1</Id>")); err != nil {
		t.Fatalf("put: %v", err)
	}

	if err := bucket.DeleteBucket(&bucket.DeleteBucketRequest{Name: "cfggone"}); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	if _, err := bucket.GetConfiguration("cfggone", bucket.ConfigurationInventory, "i1"); err == nil {
		t.Fatal("inventory configuration survived the bucket")
	}
}
