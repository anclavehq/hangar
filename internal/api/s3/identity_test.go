package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/audit"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/iam"
)

func statement(effect string, actions []string, resources ...string) string {
	quote := func(values []string) string {
		return `"` + strings.Join(values, `","`) + `"`
	}
	return `{"Effect":"` + effect + `","Action":[` + quote(actions) + `],"Resource":[` + quote(resources) + `]}`
}

func document(statements ...string) string {
	return `{"Version":"2012-10-17","Statement":[` + strings.Join(statements, ",") + `]}`
}

func allow(actions []string, resources ...string) string {
	return statement("Allow", actions, resources...)
}

func deny(actions []string, resources ...string) string {
	return statement("Deny", actions, resources...)
}

func actions(names ...string) []string { return names }

type identityFixture struct {
	*s3TestServer
}

func newIdentityFixture(t *testing.T) *identityFixture {
	t.Helper()
	return seedIdentityFixture(t, newS3TestServer(t))
}

func seedIdentityFixture(t *testing.T, s *s3TestServer) *identityFixture {
	t.Helper()

	for _, name := range []string{"alpha", "beta"} {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("seed bucket %s: %v", name, err)
		}
		for _, key := range []string{"doc.txt", "secret/doc.txt", "tmp/a.txt", "tmp/b.txt"} {
			resp := s.do(t, http.MethodPut, "/"+name+"/"+key, "", []byte("data of "+name))
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("seed %s/%s: status %d", name, key, resp.StatusCode)
			}
		}
	}
	return &identityFixture{s}
}

func (f *identityFixture) userKey(t *testing.T, user string, documents ...string) *auth.S3Key {
	t.Helper()

	if _, err := iam.CreateUser(user); err != nil {
		t.Fatalf("create user %s: %v", user, err)
	}
	for i, doc := range documents {
		name := user + "-policy-" + string(rune('a'+i))
		if _, err := iam.CreatePolicy(name, []byte(doc)); err != nil {
			t.Fatalf("create policy %s: %v", name, err)
		}
		if _, err := iam.AttachUserPolicy(user, name); err != nil {
			t.Fatalf("attach %s: %v", name, err)
		}
	}

	key, err := iam.CreateUserKey(user)
	if err != nil {
		t.Fatalf("create key of %s: %v", user, err)
	}
	return key
}

func (f *identityFixture) as(t *testing.T, key *auth.S3Key, method, path, query string, body []byte, headers map[string]string) *http.Response {
	t.Helper()

	previous := f.key
	f.key = key
	defer func() { f.key = previous }()

	req := f.sign(t, method, path, query, body)
	for name, value := range headers {
		req.Header.Set(name, value)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func (f *identityFixture) status(t *testing.T, key *auth.S3Key, method, path, query string, body []byte) int {
	t.Helper()

	resp := f.as(t, key, method, path, query, body, nil)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func (f *identityFixture) wantStatus(t *testing.T, key *auth.S3Key, want int, method, path, query string, body []byte) {
	t.Helper()

	if got := f.status(t, key, method, path, query, body); got != want {
		t.Errorf("%s %s?%s = %d, want %d", method, path, query, got, want)
	}
}

func TestIdentityReadOnlyUserIsScopedToItsBucket(t *testing.T) {
	f := newIdentityFixture(t)
	alice := f.userKey(t, "alice", document(
		allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*"),
		allow(actions("s3:ListBucket"), "arn:aws:s3:::alpha"),
	))

	f.wantStatus(t, alice, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, alice, http.StatusOK, http.MethodHead, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, alice, http.StatusOK, http.MethodGet, "/alpha", "list-type=2", nil)

	f.wantStatus(t, alice, http.StatusForbidden, http.MethodGet, "/beta/doc.txt", "", nil)
	f.wantStatus(t, alice, http.StatusForbidden, http.MethodGet, "/beta", "list-type=2", nil)
	f.wantStatus(t, alice, http.StatusForbidden, http.MethodPut, "/alpha/new.txt", "", []byte("x"))
	f.wantStatus(t, alice, http.StatusForbidden, http.MethodDelete, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, alice, http.StatusForbidden, http.MethodPut, "/gamma", "", nil)
	f.wantStatus(t, alice, http.StatusForbidden, http.MethodGet, "/", "", nil)
}

func TestIdentityUserListsOnlyWhenAllowed(t *testing.T) {
	f := newIdentityFixture(t)
	getOnly := f.userKey(t, "getter", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	f.wantStatus(t, getOnly, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, getOnly, http.StatusForbidden, http.MethodGet, "/alpha", "list-type=2", nil)

	prefixed := f.userKey(t, "prefixed", document(`{"Effect":"Allow","Action":"s3:ListBucket","Resource":"arn:aws:s3:::alpha","Condition":{"StringLike":{"s3:prefix":["tmp/*"]}}}`))
	f.wantStatus(t, prefixed, http.StatusOK, http.MethodGet, "/alpha", "list-type=2&prefix=tmp/", nil)
	f.wantStatus(t, prefixed, http.StatusForbidden, http.MethodGet, "/alpha", "list-type=2&prefix=secret/", nil)
}

func TestIdentityListBucketsAndCreateBucket(t *testing.T) {
	f := newIdentityFixture(t)
	admin := f.userKey(t, "ops", document(
		allow(actions("s3:ListAllMyBuckets"), "*"),
		allow(actions("s3:CreateBucket"), "arn:aws:s3:::team-*"),
	))

	resp := f.as(t, admin, http.MethodGet, "/", "", nil, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list buckets status = %d", resp.StatusCode)
	}
	var out ListAllMyBucketsResult
	if err := xml.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Buckets) != 2 {
		t.Errorf("listed %d buckets, want 2", len(out.Buckets))
	}

	f.wantStatus(t, admin, http.StatusOK, http.MethodPut, "/team-data", "", nil)
	f.wantStatus(t, admin, http.StatusForbidden, http.MethodPut, "/other", "", nil)
	f.wantStatus(t, admin, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestIdentityCopyObjectNeedsBothSides(t *testing.T) {
	f := newIdentityFixture(t)

	both := f.userKey(t, "copier", document(
		allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*"),
		allow(actions("s3:PutObject"), "arn:aws:s3:::beta/*"),
	))
	putOnly := f.userKey(t, "putter", document(allow(actions("s3:PutObject"), "arn:aws:s3:::beta/*")))
	getOnly := f.userKey(t, "getter", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	copyAs := func(key *auth.S3Key, source string) int {
		resp := f.as(t, key, http.MethodPut, "/beta/copied.txt", "", nil, map[string]string{"x-amz-copy-source": source})
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if got := copyAs(both, "/alpha/doc.txt"); got != http.StatusOK {
		t.Errorf("copy with both sides allowed = %d, want 200", got)
	}
	if got := copyAs(both, "/beta/doc.txt"); got != http.StatusForbidden {
		t.Errorf("copy from a source without Get = %d, want 403", got)
	}
	if got := copyAs(putOnly, "/alpha/doc.txt"); got != http.StatusForbidden {
		t.Errorf("copy with Put only = %d, want 403", got)
	}
	if got := copyAs(getOnly, "/alpha/doc.txt"); got != http.StatusForbidden {
		t.Errorf("copy with Get only = %d, want 403", got)
	}

	uploadID := initiateUpload(t, f.s3TestServer, "/beta/part.bin", nil)
	partCopy := f.as(t, putOnly, http.MethodPut, "/beta/part.bin", "partNumber=1&uploadId="+uploadID, nil, map[string]string{"x-amz-copy-source": "/alpha/doc.txt"})
	partCopy.Body.Close()
	if partCopy.StatusCode != http.StatusForbidden {
		t.Errorf("part copy with Put only = %d, want 403", partCopy.StatusCode)
	}
}

func TestIdentityDeleteObjectsIsEvaluatedPerKey(t *testing.T) {
	f := newIdentityFixture(t)
	cleaner := f.userKey(t, "cleaner", document(allow(actions("s3:DeleteObject"), "arn:aws:s3:::alpha/tmp/*")))

	body := []byte(`<Delete><Object><Key>tmp/a.txt</Key></Object><Object><Key>doc.txt</Key></Object></Delete>`)
	resp := f.as(t, cleaner, http.MethodPost, "/alpha", "delete=", body, nil)
	defer resp.Body.Close()

	var out DeleteResult
	if err := xml.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Deleted) != 1 || out.Deleted[0].Key != "tmp/a.txt" {
		t.Errorf("deleted = %+v, want only tmp/a.txt", out.Deleted)
	}
	if len(out.Errors) != 1 || out.Errors[0].Key != "doc.txt" || out.Errors[0].Code != "AccessDenied" {
		t.Errorf("errors = %+v, want AccessDenied on doc.txt", out.Errors)
	}

	f.wantStatus(t, f.key, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	nobody := f.userKey(t, "nobody", document(allow(actions("s3:GetObject"), "arn:aws:s3:::beta/*")))
	refused := f.as(t, nobody, http.MethodPost, "/alpha", "delete=", body, nil)
	defer refused.Body.Close()

	var refusal DeleteResult
	if err := xml.NewDecoder(refused.Body).Decode(&refusal); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(refusal.Deleted) != 0 || len(refusal.Errors) != 2 {
		t.Errorf("a user without Delete got deleted=%+v errors=%+v, want two refusals", refusal.Deleted, refusal.Errors)
	}
}

func TestIdentityDenyBeatsAllow(t *testing.T) {
	f := newIdentityFixture(t)
	bob := f.userKey(t, "bob", document(
		allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*"),
		deny(actions("s3:GetObject"), "arn:aws:s3:::alpha/secret/*"),
	))

	f.wantStatus(t, bob, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, bob, http.StatusForbidden, http.MethodGet, "/alpha/secret/doc.txt", "", nil)
}

func TestIdentityBucketPolicyDenyBeatsIdentityAllow(t *testing.T) {
	f := newIdentityFixture(t)
	carol := f.userKey(t, "carol", document(allow(actions("s3:GetObject", "s3:PutObject"), "arn:aws:s3:::alpha/*")))

	bucketPolicy := `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/secret/*"}]}`
	if err := bucket.PutPolicy("alpha", []byte(bucketPolicy)); err != nil {
		t.Fatalf("put bucket policy: %v", err)
	}

	f.wantStatus(t, carol, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, carol, http.StatusForbidden, http.MethodGet, "/alpha/secret/doc.txt", "", nil)
	f.wantStatus(t, carol, http.StatusOK, http.MethodPut, "/alpha/new.txt", "", []byte("x"))
}

func TestIdentityBucketPolicyAloneCanAllowAUserKey(t *testing.T) {
	f := newIdentityFixture(t)
	dave := f.userKey(t, "dave", document(allow(actions("s3:GetObject"), "arn:aws:s3:::beta/*")))

	bucketPolicy := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["` + dave.AccessKeyID + `"]},"Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/*"}]}`
	if err := bucket.PutPolicy("alpha", []byte(bucketPolicy)); err != nil {
		t.Fatalf("put bucket policy: %v", err)
	}

	f.wantStatus(t, dave, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, dave, http.StatusForbidden, http.MethodPut, "/alpha/new.txt", "", []byte("x"))

	stranger := f.userKey(t, "erin", document(allow(actions("s3:GetObject"), "arn:aws:s3:::beta/*")))
	f.wantStatus(t, stranger, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestIdentityGroupPoliciesAreInherited(t *testing.T) {
	f := newIdentityFixture(t)
	frank := f.userKey(t, "frank")

	f.wantStatus(t, frank, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)

	if _, err := iam.CreateGroup("readers"); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := iam.CreatePolicy("read-alpha", []byte(document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if _, err := iam.AttachGroupPolicy("readers", "read-alpha"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if _, err := iam.AddGroupMember("readers", "frank"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	f.wantStatus(t, frank, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	if _, err := iam.RemoveGroupMember("readers", "frank"); err != nil {
		t.Fatalf("remove member: %v", err)
	}
	f.wantStatus(t, frank, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestIdentityChangesApplyOnTheNextRequest(t *testing.T) {
	f := newIdentityFixture(t)
	gina := f.userKey(t, "gina", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	f.wantStatus(t, gina, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	if _, err := iam.DetachUserPolicy("gina", "gina-policy-a"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	f.wantStatus(t, gina, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)

	if _, err := iam.AttachUserPolicy("gina", "gina-policy-a"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	f.wantStatus(t, gina, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	if _, err := iam.SetUserDisabled("gina", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	f.wantStatus(t, gina, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)

	if _, err := iam.SetUserDisabled("gina", false); err != nil {
		t.Fatalf("enable: %v", err)
	}
	f.wantStatus(t, gina, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestIdentityDeletedUserIsRefused(t *testing.T) {
	f := newIdentityFixture(t)
	hank := f.userKey(t, "hank", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	if err := iam.DeleteUser("hank"); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	f.wantStatus(t, hank, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)

	orphan, err := auth.CreateUserS3Key("ghost")
	if err != nil {
		t.Fatalf("create orphan key: %v", err)
	}
	f.wantStatus(t, orphan, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestIdentityMalformedStoredPolicyFailsClosed(t *testing.T) {
	f := newIdentityFixture(t)
	ivan := f.userKey(t, "ivan", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	f.wantStatus(t, ivan, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	corrupt := []byte(`{"name":"ivan-policy-a","created_at":1,"document":{"Version":"2012-10-17","Statement":"nonsense"}}`)
	if err := database.LocalStore().Put([]byte("iampolicy:ivan-policy-a"), corrupt); err != nil {
		t.Fatalf("corrupt policy: %v", err)
	}

	f.wantStatus(t, ivan, http.StatusInternalServerError, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestIdentityUserKeyCannotChangeBucketPolicies(t *testing.T) {
	f := newIdentityFixture(t)
	everything := f.userKey(t, "root-like", document(allow(actions("s3:*"), "*")))

	f.wantStatus(t, everything, http.StatusOK, http.MethodPut, "/alpha/new.txt", "", []byte("x"))

	policyDoc := []byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/*"}]}`)
	f.wantStatus(t, everything, http.StatusForbidden, http.MethodPut, "/alpha", "policy=", policyDoc)
}

func TestIdentityPresignedRequestsUseThePolicies(t *testing.T) {
	f := newIdentityFixture(t)
	jane := f.userKey(t, "jane", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	for path, want := range map[string]int{"/alpha/doc.txt": http.StatusOK, "/beta/doc.txt": http.StatusForbidden} {
		if got := presignedGetStatus(t, f.s3TestServer, jane, path); got != want {
			t.Errorf("presigned GET %s = %d, want %d", path, got, want)
		}
	}

	if _, err := iam.SetUserDisabled("jane", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := presignedGetStatus(t, f.s3TestServer, jane, "/alpha/doc.txt"); got != http.StatusForbidden {
		t.Errorf("presigned GET of a disabled user = %d, want 403", got)
	}
}

func presignedGetStatus(t *testing.T, s *s3TestServer, key *auth.S3Key, path string) int {
	t.Helper()
	return presignedGetStatusWithToken(t, s, key, path, "")
}

func presignedGetStatusWithToken(t *testing.T, s *s3TestServer, key *auth.S3Key, path, token string) int {
	t.Helper()

	amzDate := s.now.Format("20060102T150405Z")
	date := s.now.Format("20060102")
	q := url.Values{}
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", key.AccessKeyID+"/"+date+"/us-east-1/s3/aws4_request")
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", "300")
	q.Set("X-Amz-SignedHeaders", "host")
	if token != "" {
		q.Set(headerSecurityToken, token)
	}

	sigReq := &Request{Method: http.MethodGet, Path: path, RawQuery: q.Encode(), Headers: http.Header{}}
	sigReq.Headers.Set("Host", s.host)
	canonical, _, err := CanonicalRequest(sigReq, []string{"host"}, PayloadUnsigned)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	stringToSign := StringToSign(amzDate, date, "us-east-1", "s3", sha256Hex(canonical))
	q.Set("X-Amz-Signature", Sign(stringToSign, DeriveSigningKey(key.SecretKey, date, "us-east-1", "s3")))

	req, err := http.NewRequest(http.MethodGet, s.url+path+"?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Host", s.host)

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("presigned GET: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestIdentityPostPolicyUploadNeedsPutObject(t *testing.T) {
	f := newIdentityFixture(t)
	reader := f.userKey(t, "reader", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))
	writer := f.userKey(t, "writer", document(allow(actions("s3:PutObject"), "arn:aws:s3:::alpha/uploads/*")))

	post := func(key *auth.S3Key, objectKey string) int {
		body, contentType := buildPostPolicyForm(t, key.AccessKeyID, key.SecretKey, "alpha", objectKey, []byte("hello"))
		req, _ := http.NewRequest(http.MethodPost, f.url+"/alpha", body)
		req.Header.Set("Content-Type", contentType)

		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatalf("post policy upload: %v", err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	if got := post(reader, "uploads/a.bin"); got != http.StatusForbidden {
		t.Errorf("upload by a read-only user = %d, want 403", got)
	}
	if got := post(writer, "uploads/a.bin"); got != http.StatusNoContent {
		t.Errorf("upload by an allowed user = %d, want 204", got)
	}
	if got := post(writer, "elsewhere/a.bin"); got != http.StatusForbidden {
		t.Errorf("upload outside the allowed prefix = %d, want 403", got)
	}

	if _, err := iam.SetUserDisabled("writer", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := post(writer, "uploads/b.bin"); got != http.StatusForbidden {
		t.Errorf("upload by a disabled user = %d, want 403", got)
	}
}

func TestIdentityMultipartFollowsPutObject(t *testing.T) {
	f := newIdentityFixture(t)
	uploader := f.userKey(t, "uploader", document(allow(actions("s3:PutObject", "s3:AbortMultipartUpload"), "arn:aws:s3:::alpha/up/*")))
	reader := f.userKey(t, "plain", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	f.wantStatus(t, reader, http.StatusForbidden, http.MethodPost, "/alpha/up/big.bin", "uploads=", nil)
	f.wantStatus(t, uploader, http.StatusForbidden, http.MethodPost, "/alpha/other/big.bin", "uploads=", nil)
	f.wantStatus(t, uploader, http.StatusOK, http.MethodPost, "/alpha/up/big.bin", "uploads=", nil)
}

func TestLegacyKeysKeepTheirPermissions(t *testing.T) {
	f := newIdentityFixture(t)

	readOnly, err := auth.CreateS3Key([]string{auth.PermRead}, []string{"alpha"})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	if _, err := iam.CreateUser("someone"); err != nil {
		t.Fatalf("create user: %v", err)
	}

	f.wantStatus(t, readOnly, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, readOnly, http.StatusForbidden, http.MethodGet, "/beta/doc.txt", "", nil)
	f.wantStatus(t, readOnly, http.StatusForbidden, http.MethodPut, "/alpha/new.txt", "", []byte("x"))
	f.wantStatus(t, readOnly, http.StatusOK, http.MethodGet, "/", "", nil)
	f.wantStatus(t, f.key, http.StatusOK, http.MethodPut, "/gamma", "", nil)
}

func TestIdentityBucketChangesCarryTheUserName(t *testing.T) {
	f := newIdentityFixture(t)
	enableAuditLog(t)
	creator := f.userKey(t, "creator", document(allow(actions("s3:CreateBucket"), "arn:aws:s3:::team-*")))

	f.wantStatus(t, creator, http.StatusOK, http.MethodPut, "/team-data", "", nil)

	events, err := audit.Tail(5)
	if err != nil || len(events) == 0 {
		t.Fatalf("audit tail: %v, %v", events, err)
	}
	last := events[len(events)-1]
	extra, _ := last.Extra.(map[string]any)
	if last.Action != "s3.bucket.create" || last.Actor != creator.AccessKeyID || extra["user"] != "creator" {
		t.Errorf("event = %+v, want s3.bucket.create by key %s with user creator", last, creator.AccessKeyID)
	}
}

func TestIdentityPolicyUpdateAppliesOnTheNextRequest(t *testing.T) {
	f := newIdentityFixture(t)
	hugo := f.userKey(t, "hugo", document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	f.wantStatus(t, hugo, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, hugo, http.StatusForbidden, http.MethodGet, "/beta/doc.txt", "", nil)

	if _, err := iam.UpdatePolicy("hugo-policy-a", []byte(document(allow(actions("s3:GetObject"), "arn:aws:s3:::beta/*")))); err != nil {
		t.Fatalf("update: %v", err)
	}
	f.wantStatus(t, hugo, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantStatus(t, hugo, http.StatusOK, http.MethodGet, "/beta/doc.txt", "", nil)

	if _, err := iam.UpdatePolicy("hugo-policy-a", []byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:*","Resource":"*"}]}`)); err == nil {
		t.Fatal("an identity policy with a Principal was accepted")
	}
	f.wantStatus(t, hugo, http.StatusOK, http.MethodGet, "/beta/doc.txt", "", nil)
}
