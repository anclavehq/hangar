package s3

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func (s *s3TestServer) anonymous(t *testing.T, method, path string, body []byte) *http.Response {
	t.Helper()

	req, err := http.NewRequest(method, s.url+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("anonymous %s %s: %v", method, path, err)
	}
	return resp
}

func (s *s3TestServer) as(t *testing.T, key *auth.S3Key, method, path, query string, body []byte) *http.Response {
	t.Helper()

	previous := s.key
	s.key = key
	defer func() { s.key = previous }()

	return s.do(t, method, path, query, body)
}

func (s *s3TestServer) putPolicy(t *testing.T, bucketName, doc string) *http.Response {
	t.Helper()
	return s.do(t, http.MethodPut, "/"+bucketName, "policy=", []byte(doc))
}

func statusOf(t *testing.T, resp *http.Response) (int, string) {
	t.Helper()

	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(body)
}

func seedPolicyBucket(t *testing.T, s *s3TestServer, name string) {
	t.Helper()

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
		t.Fatalf("create bucket %s: %v", name, err)
	}

	if status, body := statusOf(t, s.do(t, http.MethodPut, "/"+name+"/doc.txt", "", []byte("hello"))); status != http.StatusOK {
		t.Fatalf("seed object status=%d body=%s", status, body)
	}
}

func TestS3BucketPolicyLifecycle(t *testing.T) {
	s := newS3TestServer(t)
	seedPolicyBucket(t, s, "polcrud")

	publicRead := `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::polcrud/*"}}`

	if status, body := statusOf(t, s.do(t, http.MethodGet, "/polcrud", "policy=", nil)); status != http.StatusNotFound || !strings.Contains(body, "NoSuchBucketPolicy") {
		t.Fatalf("get before put status=%d body=%s", status, body)
	}

	if status, body := statusOf(t, s.putPolicy(t, "polcrud", `{"Version":"2012-10-17","Statement":[]}`)); status != http.StatusBadRequest || !strings.Contains(body, "MalformedPolicy") {
		t.Fatalf("malformed put status=%d body=%s", status, body)
	}

	if status, body := statusOf(t, s.putPolicy(t, "polcrud", publicRead)); status != http.StatusNoContent {
		t.Fatalf("put status=%d body=%s", status, body)
	}

	if status, body := statusOf(t, s.do(t, http.MethodGet, "/polcrud", "policy=", nil)); status != http.StatusOK || body != publicRead {
		t.Fatalf("get status=%d body=%s", status, body)
	}

	if status, body := statusOf(t, s.do(t, http.MethodGet, "/polcrud", "policyStatus=", nil)); status != http.StatusOK || !strings.Contains(body, "<IsPublic>true</IsPublic>") {
		t.Fatalf("policy status=%d body=%s", status, body)
	}

	if status, _ := statusOf(t, s.do(t, http.MethodDelete, "/polcrud", "policy=", nil)); status != http.StatusNoContent {
		t.Fatalf("delete status=%d", status)
	}

	if status, _ := statusOf(t, s.anonymous(t, http.MethodGet, "/polcrud/doc.txt", nil)); status != http.StatusForbidden {
		t.Fatalf("anonymous read after delete status=%d want 403", status)
	}
}

func TestS3BucketPolicyAccessDecisions(t *testing.T) {
	tests := []struct {
		name       string
		policy     string
		request    func(t *testing.T, s *s3TestServer) *http.Response
		wantStatus int
	}{
		{
			name:   "anonymous read granted by a public policy",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::polacc/*"}}`,
			request: func(t *testing.T, s *s3TestServer) *http.Response {
				return s.anonymous(t, http.MethodGet, "/polacc/doc.txt", nil)
			},
			wantStatus: http.StatusOK,
		},
		{
			name:   "anonymous write granted by policy",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::polacc/drop/*"}}`,
			request: func(t *testing.T, s *s3TestServer) *http.Response {
				return s.anonymous(t, http.MethodPut, "/polacc/drop/new.txt", []byte("dropped"))
			},
			wantStatus: http.StatusOK,
		},
		{
			name:   "anonymous write outside the granted prefix",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::polacc/drop/*"}}`,
			request: func(t *testing.T, s *s3TestServer) *http.Response {
				return s.anonymous(t, http.MethodPut, "/polacc/other.txt", []byte("nope"))
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:   "deny applies to an admin key",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::polacc/*"}}`,
			request: func(t *testing.T, s *s3TestServer) *http.Response {
				return s.do(t, http.MethodDelete, "/polacc/doc.txt", "", nil)
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:   "admin key can still remove a policy that denies everything",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:*","Resource":["arn:aws:s3:::polacc","arn:aws:s3:::polacc/*"]}}`,
			request: func(t *testing.T, s *s3TestServer) *http.Response {
				return s.do(t, http.MethodDelete, "/polacc", "policy=", nil)
			},
			wantStatus: http.StatusNoContent,
		},
		{
			name:   "policy grants a key scoped to another bucket",
			policy: `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"GRANTEE"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::polacc/*"}}`,
			request: func(t *testing.T, s *s3TestServer) *http.Response {
				return s.as(t, granteeKey(t), http.MethodGet, "/polacc/doc.txt", "", nil)
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			seedPolicyBucket(t, s, "polacc")

			grantee := granteeKey(t)
			doc := strings.ReplaceAll(tc.policy, "GRANTEE", grantee.AccessKeyID)
			if status, body := statusOf(t, s.putPolicy(t, "polacc", doc)); status != http.StatusNoContent {
				t.Fatalf("put policy status=%d body=%s", status, body)
			}

			if status, body := statusOf(t, tc.request(t, s)); status != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", status, tc.wantStatus, body)
			}
		})
	}
}

var cachedGrantee *auth.S3Key

func granteeKey(t *testing.T) *auth.S3Key {
	t.Helper()

	if cachedGrantee != nil {
		if k, err := auth.GetS3Key(cachedGrantee.AccessKeyID); err == nil && k != nil {
			return cachedGrantee
		}
	}

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "granteehome"}); err != nil && !strings.Contains(err.Error(), "exists") {
		t.Fatalf("create grantee bucket: %v", err)
	}

	k, err := auth.CreateS3Key([]string{auth.PermRead}, []string{"granteehome"})
	if err != nil {
		t.Fatalf("create grantee key: %v", err)
	}
	cachedGrantee = k
	return k
}

func TestS3PublicAccessBlock(t *testing.T) {
	publicRead := `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::polpab/*"}}`

	tests := []struct {
		name  string
		block bucket.PublicAccessBlock
		check func(t *testing.T, s *s3TestServer)
	}{
		{
			name:  "block public policy refuses a public policy",
			block: bucket.PublicAccessBlock{BlockPublicPolicy: true},
			check: func(t *testing.T, s *s3TestServer) {
				if status, body := statusOf(t, s.putPolicy(t, "polpab", publicRead)); status != http.StatusForbidden {
					t.Fatalf("put public policy status=%d want 403 body=%s", status, body)
				}
			},
		},
		{
			name:  "block public policy refuses a policy open to every address",
			block: bucket.PublicAccessBlock{BlockPublicPolicy: true},
			check: func(t *testing.T, s *s3TestServer) {
				everyAddress := `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::polpab/*","Condition":{"IpAddress":{"aws:SourceIp":"0.0.0.0/0"}}}}`
				if status, body := statusOf(t, s.putPolicy(t, "polpab", everyAddress)); status != http.StatusForbidden {
					t.Fatalf("put policy status=%d want 403 body=%s", status, body)
				}
			},
		},
		{
			name:  "restrict public buckets ignores a public policy for anonymous reads",
			block: bucket.PublicAccessBlock{RestrictPublicBuckets: true},
			check: func(t *testing.T, s *s3TestServer) {
				if status, body := statusOf(t, s.putPolicy(t, "polpab", publicRead)); status != http.StatusNoContent {
					t.Fatalf("put policy status=%d body=%s", status, body)
				}
				if status, _ := statusOf(t, s.anonymous(t, http.MethodGet, "/polpab/doc.txt", nil)); status != http.StatusForbidden {
					t.Fatalf("anonymous read status=%d want 403", status)
				}
			},
		},
		{
			name:  "ignore public acls hides a public bucket",
			block: bucket.PublicAccessBlock{IgnorePublicAcls: true},
			check: func(t *testing.T, s *s3TestServer) {
				if _, err := bucket.UpdatePublic("polpab", true); err != nil {
					t.Fatalf("make public: %v", err)
				}
				if status, _ := statusOf(t, s.anonymous(t, http.MethodGet, "/polpab/doc.txt", nil)); status != http.StatusForbidden {
					t.Fatalf("anonymous read status=%d want 403", status)
				}
			},
		},
		{
			name:  "block public acls refuses making the bucket public",
			block: bucket.PublicAccessBlock{BlockPublicAcls: true},
			check: func(t *testing.T, s *s3TestServer) {
				if _, err := bucket.UpdatePublic("polpab", true); err == nil {
					t.Fatal("bucket became public despite BlockPublicAcls")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			seedPolicyBucket(t, s, "polpab")

			body := []byte(`<PublicAccessBlockConfiguration><BlockPublicAcls>` + boolXML(tc.block.BlockPublicAcls) +
				`</BlockPublicAcls><IgnorePublicAcls>` + boolXML(tc.block.IgnorePublicAcls) +
				`</IgnorePublicAcls><BlockPublicPolicy>` + boolXML(tc.block.BlockPublicPolicy) +
				`</BlockPublicPolicy><RestrictPublicBuckets>` + boolXML(tc.block.RestrictPublicBuckets) +
				`</RestrictPublicBuckets></PublicAccessBlockConfiguration>`)
			if status, resp := statusOf(t, s.do(t, http.MethodPut, "/polpab", "publicAccessBlock=", body)); status != http.StatusOK {
				t.Fatalf("put public access block status=%d body=%s", status, resp)
			}

			if status, resp := statusOf(t, s.do(t, http.MethodGet, "/polpab", "publicAccessBlock=", nil)); status != http.StatusOK || !strings.Contains(resp, "PublicAccessBlockConfiguration") {
				t.Fatalf("get public access block status=%d body=%s", status, resp)
			}

			tc.check(t, s)
		})
	}
}

func boolXML(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func TestS3AccessControlManagementRequiresAdmin(t *testing.T) {
	selfGrant := `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"WRITER"},"Action":["s3:PutBucketPolicy","s3:DeleteBucketPolicy","s3:PutBucketPublicAccessBlock"],"Resource":"arn:aws:s3:::polmgmt"}}`
	blockBody := []byte(`<PublicAccessBlockConfiguration><BlockPublicPolicy>true</BlockPublicPolicy></PublicAccessBlockConfiguration>`)

	requests := []struct {
		name       string
		method     string
		query      string
		body       []byte
		wantStatus int
	}{
		{"put policy", http.MethodPut, "policy=", []byte(selfGrant), http.StatusNoContent},
		{"delete policy", http.MethodDelete, "policy=", nil, http.StatusNoContent},
		{"put public access block", http.MethodPut, "publicAccessBlock=", blockBody, http.StatusOK},
		{"delete public access block", http.MethodDelete, "publicAccessBlock=", nil, http.StatusNoContent},
	}

	callers := []struct {
		name    string
		perms   []string
		buckets []string
		granted bool
	}{
		{name: "write key", perms: []string{auth.PermRead, auth.PermWrite}},
		{name: "write key granted by the policy", perms: []string{auth.PermRead, auth.PermWrite}, granted: true},
		{name: "admin key scoped to another bucket", perms: []string{auth.PermAdmin}, buckets: []string{"granteehome"}},
	}

	for _, caller := range callers {
		for _, req := range requests {
			t.Run(caller.name+"/"+req.name, func(t *testing.T) {
				s := newS3TestServer(t)
				seedPolicyBucket(t, s, "polmgmt")
				if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "granteehome"}); err != nil {
					t.Fatalf("create other bucket: %v", err)
				}

				key, err := auth.CreateS3Key(caller.perms, caller.buckets)
				if err != nil {
					t.Fatalf("create key: %v", err)
				}

				body := bytes.ReplaceAll(req.body, []byte("WRITER"), []byte(key.AccessKeyID))
				if caller.granted {
					grant := strings.ReplaceAll(selfGrant, "WRITER", key.AccessKeyID)
					if status, resp := statusOf(t, s.putPolicy(t, "polmgmt", grant)); status != http.StatusNoContent {
						t.Fatalf("put grant status=%d body=%s", status, resp)
					}
				}

				if status, resp := statusOf(t, s.as(t, key, req.method, "/polmgmt", req.query, body)); status != http.StatusForbidden {
					t.Fatalf("status=%d want 403 body=%s", status, resp)
				}

				if status, resp := statusOf(t, s.do(t, req.method, "/polmgmt", req.query, body)); status != req.wantStatus {
					t.Fatalf("admin status=%d want %d body=%s", status, req.wantStatus, resp)
				}
			})
		}
	}
}

func TestPolicySourceIPUsesTheTrustedClientAddress(t *testing.T) {
	const allowDocumentationNet = `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::polip/*","Condition":{"IpAddress":{"aws:SourceIp":"203.0.113.0/24"}}}}`

	tests := []struct {
		name           string
		trustedProxies string
		wantStatus     int
	}{
		{name: "a spoofed X-Forwarded-For from an untrusted peer is ignored", wantStatus: http.StatusForbidden},
		{name: "X-Forwarded-For from a trusted peer is the source address", trustedProxies: "127.0.0.1/32", wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HANGAR_API_TRUSTED_PROXIES", tt.trustedProxies)
			s := newS3TestServer(t)
			seedPolicyBucket(t, s, "polip")

			if status, body := statusOf(t, s.putPolicy(t, "polip", allowDocumentationNet)); status != http.StatusNoContent {
				t.Fatalf("put policy status=%d body=%s", status, body)
			}

			req, err := http.NewRequest(http.MethodGet, s.url+"/polip/doc.txt", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			req.Header.Set("X-Forwarded-For", "203.0.113.7")

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("anonymous get: %v", err)
			}
			if status, body := statusOf(t, resp); status != tt.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", status, tt.wantStatus, body)
			}
		})
	}
}
