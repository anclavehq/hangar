package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3StubsBucket(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "stubb"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	tests := []struct {
		name       string
		method     string
		query      string
		body       []byte
		wantStatus int
	}{
		{"get acl", http.MethodGet, "acl=", nil, http.StatusOK},
		{"put acl arbitrary body not implemented", http.MethodPut, "acl=", []byte("<x/>"), http.StatusNotImplemented},
		{"get policy 404", http.MethodGet, "policy=", nil, http.StatusNotFound},
		{"put malformed policy", http.MethodPut, "policy=", []byte("{}"), http.StatusBadRequest},
		{"delete policy", http.MethodDelete, "policy=", nil, http.StatusNoContent},
		{"delete website", http.MethodDelete, "website=", nil, http.StatusNoContent},
		{"get notification", http.MethodGet, "notification=", nil, http.StatusOK},
		{"put notification malformed", http.MethodPut, "notification=", []byte("<x/>"), http.StatusBadRequest},
		{"put notification empty", http.MethodPut, "notification=", []byte("<NotificationConfiguration/>"), http.StatusOK},
		{"get requestPayment", http.MethodGet, "requestPayment=", nil, http.StatusOK},
		{"put requestPayment", http.MethodPut, "requestPayment=", []byte("<x/>"), http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, tt.method, "/stubb", tt.query, tt.body)
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}

func TestS3StubsObjectACL(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "objaclb"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	resp := s.do(t, http.MethodPut, "/objaclb/k", "", []byte("x"))
	resp.Body.Close()

	resp = s.do(t, http.MethodGet, "/objaclb/k", "acl=", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get acl status=%d", resp.StatusCode)
	}
	var out AccessControlPolicyXML
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v body=%s", err, body)
	}
	if len(out.AccessControlList) != 1 || out.AccessControlList[0].Permission != "FULL_CONTROL" {
		t.Fatalf("bad ACL: %+v", out)
	}

	resp = s.do(t, http.MethodPut, "/objaclb/k", "acl=", []byte("<x/>"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("put acl status=%d want 501", resp.StatusCode)
	}

	resp = s.do(t, http.MethodPut, "/objaclb/k", "acl=", body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put acl with owner full control document status=%d want 200", resp.StatusCode)
	}
}

func TestS3PutACLAcceptsOnlyPrivate(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "aclonly"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	resp := s.do(t, http.MethodPut, "/aclonly/k", "", []byte("x"))
	resp.Body.Close()

	owner := s.key.AccessKeyID
	ownerPolicy := `<AccessControlPolicy xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Owner><ID>` + owner + `</ID></Owner>` +
		`<AccessControlList><Grant><Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>` + owner + `</ID></Grantee>` +
		`<Permission>FULL_CONTROL</Permission></Grant></AccessControlList></AccessControlPolicy>`
	publicPolicy := `<AccessControlPolicy><Owner><ID>` + owner + `</ID></Owner><AccessControlList>` +
		`<Grant><Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>` + owner + `</ID></Grantee><Permission>FULL_CONTROL</Permission></Grant>` +
		`<Grant><Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="Group"><URI>http://acs.amazonaws.com/groups/global/AllUsers</URI></Grantee><Permission>READ</Permission></Grant>` +
		`</AccessControlList></AccessControlPolicy>`

	tests := []struct {
		name       string
		path       string
		headers    map[string]string
		body       string
		wantStatus int
	}{
		{"bucket canned private", "/aclonly", map[string]string{"x-amz-acl": "private"}, "", http.StatusOK},
		{"bucket canned public-read", "/aclonly", map[string]string{"x-amz-acl": "public-read"}, "", http.StatusNotImplemented},
		{"bucket grant header", "/aclonly", map[string]string{"x-amz-grant-read": "uri=http://acs.amazonaws.com/groups/global/AllUsers"}, "", http.StatusNotImplemented},
		{"bucket owner full control body", "/aclonly", nil, ownerPolicy, http.StatusOK},
		{"bucket public grant body", "/aclonly", nil, publicPolicy, http.StatusNotImplemented},
		{"bucket empty request", "/aclonly", nil, "", http.StatusNotImplemented},
		{"object canned private", "/aclonly/k", map[string]string{"x-amz-acl": "private"}, "", http.StatusOK},
		{"object canned public-read", "/aclonly/k", map[string]string{"x-amz-acl": "public-read"}, "", http.StatusNotImplemented},
		{"object owner full control body", "/aclonly/k", nil, ownerPolicy, http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := s.sign(t, http.MethodPut, tt.path, "acl=", []byte(tt.body))
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			rb, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d body=%s", r.StatusCode, tt.wantStatus, rb)
			}
		})
	}
}

func TestS3BucketStubWritesRequirePermission(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "stubperm"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	readOnly, err := auth.CreateS3Key([]string{auth.PermRead}, nil)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	s.key = readOnly

	tests := []struct {
		name   string
		method string
		query  string
		body   []byte
	}{
		{"delete policy", http.MethodDelete, "policy=", nil},
		{"put notification", http.MethodPut, "notification=", []byte("<NotificationConfiguration/>")},
		{"put requestPayment", http.MethodPut, "requestPayment=", []byte("<RequestPaymentConfiguration><Payer>BucketOwner</Payer></RequestPaymentConfiguration>")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, tt.method, "/stubperm", tt.query, tt.body)
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("status=%d want 403", resp.StatusCode)
			}
		})
	}
}
