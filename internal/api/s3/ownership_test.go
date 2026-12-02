package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func ownershipBody(rules ...string) []byte {
	var b strings.Builder
	b.WriteString(`<OwnershipControls xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, r := range rules {
		b.WriteString("<Rule><ObjectOwnership>" + r + "</ObjectOwnership></Rule>")
	}
	b.WriteString("</OwnershipControls>")
	return []byte(b.String())
}

func TestS3BucketOwnershipControlsRoundTrip(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "own"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	resp := s.do(t, http.MethodGet, "/own", "ownershipControls=", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get before put: %d, want 404", resp.StatusCode)
	}

	resp = s.do(t, http.MethodPut, "/own", "ownershipControls=", ownershipBody("BucketOwnerEnforced"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put: %d", resp.StatusCode)
	}

	resp = s.do(t, http.MethodGet, "/own", "ownershipControls=", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get: %d body=%s", resp.StatusCode, body)
	}

	var got ownershipControlsXML
	if err := xml.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Rules) != 1 || got.Rules[0].ObjectOwnership != "BucketOwnerEnforced" {
		t.Fatalf("rules = %+v, want one BucketOwnerEnforced rule", got.Rules)
	}

	resp = s.do(t, http.MethodDelete, "/own", "ownershipControls=", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}

	resp = s.do(t, http.MethodGet, "/own", "ownershipControls=", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get after delete: %d, want 404", resp.StatusCode)
	}
}

func TestS3BucketOwnershipControlsRejectsInvalidDocuments(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ownbad"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	tests := []struct {
		name     string
		body     []byte
		wantCode string
	}{
		{name: "unknown ownership", body: ownershipBody("Everyone"), wantCode: "InvalidArgument"},
		{name: "no rule", body: ownershipBody(), wantCode: "MalformedXML"},
		{name: "two rules", body: ownershipBody("ObjectWriter", "BucketOwnerPreferred"), wantCode: "MalformedXML"},
		{name: "not xml", body: []byte("nope"), wantCode: "MalformedXML"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, http.MethodPut, "/ownbad", "ownershipControls=", tt.body)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), tt.wantCode) {
				t.Fatalf("status %d body %s, want 400 %s", resp.StatusCode, body, tt.wantCode)
			}
		})
	}
}

func TestS3BucketOwnershipControlsGoWithTheBucket(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "owngone"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	resp := s.do(t, http.MethodPut, "/owngone", "ownershipControls=", ownershipBody("ObjectWriter"))
	resp.Body.Close()

	if err := bucket.DeleteBucket(&bucket.DeleteBucketRequest{Name: "owngone"}); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	if _, err := bucket.GetOwnershipControls("owngone"); err == nil {
		t.Fatal("ownership controls survived the bucket")
	}
}
