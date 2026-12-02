package s3

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/audit"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/sts"
)

var (
	readAlphaPolicy = document(
		allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*"),
		allow(actions("s3:ListBucket"), "arn:aws:s3:::alpha"),
	)
	devClaims = map[string][]string{"groups": {"dev"}}
)

func TestSTSWebIdentityIssuesCredentialsWithinTheRolePolicy(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	status, body := f.postSTS(t, webIdentityForm("analysts", f.idp.token(t, nil)))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}

	var out webIdentityXML
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(out.Credentials.AccessKeyID, "HSTS") || out.Credentials.SecretAccessKey == "" || out.Credentials.SessionToken == "" {
		t.Errorf("credentials = %+v", out.Credentials)
	}
	if want := f.clock.now().Add(time.Hour).Format("2006-01-02T15:04:05Z"); out.Credentials.Expiration != want {
		t.Errorf("Expiration = %q, want %q", out.Credentials.Expiration, want)
	}
	if out.Subject != "alice-sub" || out.Audience != stsTestAudience || out.Provider != f.idp.server.URL || out.RequestID == "" {
		t.Errorf("web identity fields = %+v", out)
	}
	if out.User.Arn != "arn:hangar:sts:::assumed-role/analysts/alice-session" || !strings.HasSuffix(out.User.AssumedRoleID, ":alice-session") {
		t.Errorf("AssumedRoleUser = %+v", out.User)
	}

	creds := credsOf(out.Credentials)
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha", "list-type=2", nil)

	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/beta/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodPut, "/alpha/new.txt", "", []byte("x"))
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodDelete, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/", "", nil)
}

func TestSTSSessionCredentialsNeedTheirSecurityToken(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))

	tests := []struct {
		name    string
		headers map[string]string
		want    int
		code    string
	}{
		{name: "right token", headers: map[string]string{headerSecurityToken: creds.token}, want: http.StatusOK},
		{name: "no token", headers: nil, want: http.StatusBadRequest, code: "InvalidToken"},
		{name: "wrong token", headers: map[string]string{headerSecurityToken: creds.token + "x"}, want: http.StatusBadRequest, code: "InvalidToken"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := f.as(t, creds.key, http.MethodGet, "/alpha/doc.txt", "", nil, tc.headers)
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.code != "" {
				if got := s3ErrorCode(t, resp); got != tc.code {
					t.Errorf("code = %q, want %q", got, tc.code)
				}
				return
			}
			resp.Body.Close()
		})
	}
}

func TestSTSOtherKeysMustNotCarryASecurityToken(t *testing.T) {
	f := newSTSFixture(t)
	alice := f.userKey(t, "alice", readAlphaPolicy)
	headers := map[string]string{headerSecurityToken: "any-token"}

	for name, key := range map[string]*struct{ resp func() *http.Response }{
		"legacy key": {resp: func() *http.Response { return f.as(t, f.key, http.MethodGet, "/alpha/doc.txt", "", nil, headers) }},
		"user key":   {resp: func() *http.Response { return f.as(t, alice, http.MethodGet, "/alpha/doc.txt", "", nil, headers) }},
	} {
		resp := key.resp()
		if resp.StatusCode != http.StatusBadRequest || s3ErrorCode(t, resp) != "InvalidToken" {
			t.Errorf("%s with a security token: want 400 InvalidToken", name)
		}
	}
}

func TestSTSSessionExpires(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))

	f.advance(time.Hour - time.Second)
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	f.advance(time.Second)
	resp := f.asSession(t, creds, http.MethodGet, "/alpha/doc.txt", "", nil, nil)
	if resp.StatusCode != http.StatusBadRequest || s3ErrorCode(t, resp) != "ExpiredToken" {
		t.Errorf("expired session: want 400 ExpiredToken, got %d", resp.StatusCode)
	}

	if _, err := iam.LookupSession(creds.key.AccessKeyID); err == nil {
		t.Error("an expired session found at use must be deleted")
	}
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestSTSSessionDurationIsBoundedByTheRole(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	if _, err := iam.CreateRole("short", 1800); err != nil {
		t.Fatalf("create role: %v", err)
	}
	if _, err := iam.SetRoleTrust("short", oidcTrustEntry(devClaims)); err != nil {
		t.Fatalf("set trust: %v", err)
	}

	form := webIdentityForm("analysts", f.idp.token(t, nil))
	form.Set("DurationSeconds", "7200")
	f.wantSTSError(t, form, http.StatusBadRequest, "ValidationError")

	form.Set("DurationSeconds", "899")
	f.wantSTSError(t, form, http.StatusBadRequest, "ValidationError")

	form.Set("DurationSeconds", "soon")
	f.wantSTSError(t, form, http.StatusBadRequest, "ValidationError")

	form = webIdentityForm("short", f.idp.token(t, nil))
	status, body := f.postSTS(t, form)
	var defaulted webIdentityXML
	if err := xml.Unmarshal(body, &defaulted); status != http.StatusOK || err != nil {
		t.Fatalf("default duration on a short role = %d %v: %s", status, err, body)
	}
	if want := f.clock.now().Add(30 * time.Minute).Format("2006-01-02T15:04:05Z"); defaulted.Credentials.Expiration != want {
		t.Errorf("the default duration must be capped by the role: Expiration = %q, want %q", defaulted.Credentials.Expiration, want)
	}

	form = webIdentityForm("analysts", f.idp.token(t, nil))
	form.Set("DurationSeconds", "900")
	creds := f.webIdentityWith(t, form)
	f.advance(15 * time.Minute)
	if got := f.sessionStatus(t, creds, http.MethodGet, "/alpha/doc.txt", "", nil); got != http.StatusBadRequest {
		t.Errorf("a 900 second session after 900 seconds = %d, want 400 ExpiredToken", got)
	}
}

func TestSTSDeletingTheRoleEndsItsSessions(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	f.createRole(t, "others", oidcTrustEntry(devClaims), readAlphaPolicy)
	doomed := f.webIdentity(t, "analysts", f.idp.token(t, nil))
	survivor := f.webIdentity(t, "others", f.idp.token(t, nil))

	f.wantSessionStatus(t, doomed, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	if err := iam.DeleteRole("analysts"); err != nil {
		t.Fatalf("delete role: %v", err)
	}

	f.wantSessionStatus(t, doomed, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, survivor, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestSTSRevokedSessionIsRefused(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))

	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	if err := iam.RevokeSession(creds.key.AccessKeyID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestSTSRoleChangesApplyToLiveSessions(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))

	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	if _, err := iam.DetachRolePolicy("analysts", "analysts-policy-0"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestSTSSessionPolicyNarrowsTheRole(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "writers", oidcTrustEntry(devClaims), document(allow(actions("s3:GetObject", "s3:PutObject"), "arn:aws:s3:::alpha/*")))

	sessionPolicy := document(
		allow(actions("s3:GetObject", "s3:DeleteObject"), "arn:aws:s3:::alpha/doc.txt"),
		allow(actions("s3:GetObject"), "arn:aws:s3:::beta/*"),
	)
	form := webIdentityForm("writers", f.idp.token(t, nil))
	form.Set("Policy", sessionPolicy)
	narrowed := f.webIdentityWith(t, form)
	full := f.webIdentity(t, "writers", f.idp.token(t, nil))

	f.wantSessionStatus(t, narrowed, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, narrowed, http.StatusForbidden, http.MethodGet, "/alpha/tmp/a.txt", "", nil)
	f.wantSessionStatus(t, narrowed, http.StatusForbidden, http.MethodPut, "/alpha/doc.txt", "", []byte("x"))
	f.wantSessionStatus(t, narrowed, http.StatusForbidden, http.MethodDelete, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, narrowed, http.StatusForbidden, http.MethodGet, "/beta/doc.txt", "", nil)

	f.wantSessionStatus(t, full, http.StatusOK, http.MethodGet, "/alpha/tmp/a.txt", "", nil)
	f.wantSessionStatus(t, full, http.StatusOK, http.MethodPut, "/alpha/new.txt", "", []byte("x"))
}

func TestSTSSessionPolicyDenyApplies(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "readers", oidcTrustEntry(devClaims), document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*")))

	form := webIdentityForm("readers", f.idp.token(t, nil))
	form.Set("Policy", document(allow(actions("s3:*"), "*"), deny(actions("s3:GetObject"), "arn:aws:s3:::alpha/secret/*")))
	creds := f.webIdentityWith(t, form)

	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/secret/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodPut, "/alpha/new.txt", "", []byte("x"))
}

func TestSTSSessionPolicyIsValidated(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	for name, policy := range map[string]string{
		"not json":         "nope",
		"bad version":      `{"Version":"x","Statement":[]}`,
		"with a principal": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"*"}]}`,
		"over 2 KiB":       document(allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/"+strings.Repeat("a", 2100))),
	} {
		form := webIdentityForm("analysts", f.idp.token(t, nil))
		form.Set("Policy", policy)

		status, body := f.postSTS(t, form)
		if status != http.StatusBadRequest || decodeSTSError(t, body).Code != "MalformedPolicyDocument" {
			t.Errorf("%s: %d %s, want 400 MalformedPolicyDocument", name, status, body)
		}
	}
}

func TestSTSSessionsOfRolesAreAuthorizedForEveryOperationShape(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "copier", oidcTrustEntry(devClaims), document(
		allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/*"),
		allow(actions("s3:PutObject", "s3:AbortMultipartUpload"), "arn:aws:s3:::beta/*"),
		allow(actions("s3:DeleteObject"), "arn:aws:s3:::alpha/tmp/*"),
	))
	creds := f.webIdentity(t, "copier", f.idp.token(t, nil))

	copyFrom := func(source string) int {
		resp := f.asSession(t, creds, http.MethodPut, "/beta/copied.txt", "", nil, map[string]string{"x-amz-copy-source": source})
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if got := copyFrom("/alpha/doc.txt"); got != http.StatusOK {
		t.Errorf("copy from a readable source = %d, want 200", got)
	}
	if got := copyFrom("/beta/doc.txt"); got != http.StatusForbidden {
		t.Errorf("copy from a source the role cannot read = %d, want 403", got)
	}

	body := []byte(`<Delete><Object><Key>tmp/a.txt</Key></Object><Object><Key>doc.txt</Key></Object></Delete>`)
	resp := f.asSession(t, creds, http.MethodPost, "/alpha", "delete=", body, nil)
	defer resp.Body.Close()
	var deleted DeleteResult
	if err := xml.NewDecoder(resp.Body).Decode(&deleted); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(deleted.Deleted) != 1 || deleted.Deleted[0].Key != "tmp/a.txt" || len(deleted.Errors) != 1 || deleted.Errors[0].Code != "AccessDenied" {
		t.Errorf("DeleteObjects = %+v, want only tmp/a.txt deleted", deleted)
	}

	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodPost, "/beta/up/big.bin", "uploads=", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodPost, "/alpha/up/big.bin", "uploads=", nil)
	f.wantSessionStatus(t, creds, http.StatusBadRequest, http.MethodGet, "/alpha/doc.txt", "tagging=&acl=", nil)
}

func TestSTSPresignedURLsCarryTheSecurityToken(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))

	presign := func(withToken string) int {
		return presignedGetStatusWithToken(t, f.s3TestServer, creds.key, "/alpha/doc.txt", withToken)
	}

	if got := presign(creds.token); got != http.StatusOK {
		t.Errorf("presigned GET with the token = %d, want 200", got)
	}
	if got := presign(""); got != http.StatusBadRequest {
		t.Errorf("presigned GET without the token = %d, want 400", got)
	}
	if got := presign("wrong"); got != http.StatusBadRequest {
		t.Errorf("presigned GET with a wrong token = %d, want 400", got)
	}

	if err := iam.RevokeSession(creds.key.AccessKeyID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if got := presign(creds.token); got != http.StatusForbidden {
		t.Errorf("presigned GET of a revoked session = %d, want 403", got)
	}
}

func TestSTSBrowserUploadWithASession(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "uploaders", oidcTrustEntry(devClaims), document(allow(actions("s3:PutObject"), "arn:aws:s3:::alpha/uploads/*")))
	creds := f.webIdentity(t, "uploaders", f.idp.token(t, nil))

	post := func(objectKey, token string) int {
		form := postPolicyForm{key: objectKey}
		if token != "" {
			form.fields = map[string]string{"x-amz-security-token": token}
			form.conditions = []interface{}{map[string]string{"x-amz-security-token": token}}
		}

		body, contentType := buildPostPolicyFormWith(t, creds.key.AccessKeyID, creds.key.SecretKey, "alpha", form, []byte("hello"))
		req, _ := http.NewRequest(http.MethodPost, f.url+"/alpha", body)
		req.Header.Set("Content-Type", contentType)

		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	if got := post("uploads/a.bin", creds.token); got != http.StatusNoContent {
		t.Errorf("upload with the token = %d, want 204", got)
	}
	if got := post("uploads/a.bin", ""); got != http.StatusBadRequest {
		t.Errorf("upload without the token = %d, want 400", got)
	}
	if got := post("uploads/a.bin", "wrong"); got != http.StatusBadRequest {
		t.Errorf("upload with a wrong token = %d, want 400", got)
	}
	if got := post("elsewhere/a.bin", creds.token); got != http.StatusForbidden {
		t.Errorf("upload outside the role policy = %d, want 403", got)
	}
}

func TestSTSAssumeRoleByAnIAMUser(t *testing.T) {
	f := newSTSFixture(t)
	alice := f.userKey(t, "alice")
	f.userKey(t, "bob")
	f.createRole(t, "analysts", []iam.TrustEntry{{Type: iam.TrustTypeUser, Name: "alice"}}, readAlphaPolicy)

	creds := f.assumeRoleAs(t, alice, "analysts")
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/beta/doc.txt", "", nil)

	t.Run("a user outside the trust", func(t *testing.T) {
		bob, err := iam.CreateUserKey("bob")
		if err != nil {
			t.Fatalf("create key: %v", err)
		}
		status, body := f.signedSTS(t, bob, "sts", assumeRoleForm("analysts"), nil)
		if status != http.StatusForbidden || decodeSTSError(t, body).Code != "AccessDenied" {
			t.Errorf("= %d %s, want 403 AccessDenied", status, body)
		}
	})

	t.Run("a legacy key", func(t *testing.T) {
		status, body := f.signedSTS(t, f.key, "sts", assumeRoleForm("analysts"), nil)
		if status != http.StatusForbidden || decodeSTSError(t, body).Code != "AccessDenied" {
			t.Errorf("= %d %s, want 403 AccessDenied", status, body)
		}
	})

	t.Run("session credentials", func(t *testing.T) {
		status, body := f.signedSTS(t, creds.key, "sts", assumeRoleForm("analysts"), map[string]string{headerSecurityToken: creds.token})
		if status != http.StatusForbidden || decodeSTSError(t, body).Code != "AccessDenied" {
			t.Errorf("with the token = %d %s, want 403 AccessDenied", status, body)
		}

		status, body = f.signedSTS(t, creds.key, "sts", assumeRoleForm("analysts"), nil)
		if status != http.StatusForbidden {
			t.Errorf("without the token = %d %s, want 403", status, body)
		}
	})

	t.Run("unknown role and role without trust", func(t *testing.T) {
		if _, err := iam.CreateRole("untrusted", 0); err != nil {
			t.Fatalf("create role: %v", err)
		}
		for _, role := range []string{"ghost", "untrusted"} {
			status, body := f.signedSTS(t, alice, "sts", assumeRoleForm(role), nil)
			if status != http.StatusForbidden || decodeSTSError(t, body).Code != "AccessDenied" {
				t.Errorf("role %s = %d %s, want 403 AccessDenied", role, status, body)
			}
		}
	})

	t.Run("a disabled user, and its sessions", func(t *testing.T) {
		if _, err := iam.SetUserDisabled("alice", true); err != nil {
			t.Fatalf("disable: %v", err)
		}

		f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
		status, _ := f.signedSTS(t, alice, "sts", assumeRoleForm("analysts"), nil)
		if status != http.StatusForbidden {
			t.Errorf("AssumeRole by a disabled user = %d, want 403", status)
		}

		if _, err := iam.SetUserDisabled("alice", false); err != nil {
			t.Fatalf("enable: %v", err)
		}
	})

	t.Run("a deleted user ends its sessions", func(t *testing.T) {
		f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)
		if err := iam.DeleteUser("alice"); err != nil {
			t.Fatalf("delete user: %v", err)
		}
		f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
	})
}

func TestSTSSigningServiceIsAcceptedOnlyOnTheSTSEndpoint(t *testing.T) {
	f := newSTSFixture(t)
	alice := f.userKey(t, "alice", readAlphaPolicy)
	f.createRole(t, "analysts", []iam.TrustEntry{{Type: iam.TrustTypeUser, Name: "alice"}}, readAlphaPolicy)

	status, body := f.signedSTS(t, alice, "s3", assumeRoleForm("analysts"), nil)
	if status == http.StatusOK {
		t.Errorf("AssumeRole signed for s3 was accepted: %s", body)
	}

	if got := stsScopedGetStatus(t, f, alice, "/alpha/doc.txt"); got == http.StatusOK {
		t.Error("an S3 request signed with the sts scope was accepted")
	}
}

func TestSTSDisabledAnswersNotFound(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))
	alice := f.userKey(t, "alice")

	config.SetSTSForTest(false)
	off := startClockedServer(t, f.clock)
	disabled := &stsFixture{identityFixture: &identityFixture{off}, clock: f.clock, idp: f.idp}
	hitsBefore := f.idp.hits.Load()

	for name, send := range map[string]func() int{
		"web identity": func() int {
			status, _ := disabled.postSTS(t, webIdentityForm("analysts", f.idp.token(t, nil)))
			return status
		},
		"assume role": func() int {
			status, _ := disabled.signedSTS(t, alice, "sts", assumeRoleForm("analysts"), nil)
			return status
		},
		"query string": func() int {
			resp, err := disabled.client.Post(disabled.url+"/?"+webIdentityForm("analysts", "x").Encode(), stsFormType, nil)
			if err != nil {
				t.Fatalf("post: %v", err)
			}
			resp.Body.Close()
			return resp.StatusCode
		},
	} {
		if got := send(); got != http.StatusNotFound {
			t.Errorf("%s with STS disabled = %d, want 404", name, got)
		}
	}
	if f.idp.hits.Load() != hitsBefore {
		t.Error("a provider was contacted while STS is disabled")
	}

	resp := disabled.asSession(t, creds, http.MethodGet, "/alpha/doc.txt", "", nil, nil)
	if resp.StatusCode != http.StatusForbidden || s3ErrorCode(t, resp) != "InvalidAccessKeyId" {
		t.Errorf("a session key on a server with STS disabled: want 403 InvalidAccessKeyId, got %d", resp.StatusCode)
	}
}

func TestSTSRejectsBadRequests(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	f.createRole(t, "closed", nil, readAlphaPolicy)
	f.createRole(t, "unknown-provider", []iam.TrustEntry{{Type: iam.TrustTypeOIDC, Provider: "nowhere", Claims: devClaims}}, readAlphaPolicy)

	mutate := func(change func(url.Values)) url.Values {
		form := webIdentityForm("analysts", f.idp.token(t, nil))
		change(form)
		return form
	}

	tests := []struct {
		name   string
		form   url.Values
		status int
		code   string
	}{
		{name: "unknown action", form: mutate(func(v url.Values) { v.Set("Action", "GetCallerIdentity") }), status: 400, code: "InvalidAction"},
		{name: "missing action", form: mutate(func(v url.Values) { v.Del("Action") }), status: 400, code: "InvalidAction"},
		{name: "wrong version", form: mutate(func(v url.Values) { v.Set("Version", "2010-01-01") }), status: 400, code: "ValidationError"},
		{name: "missing version", form: mutate(func(v url.Values) { v.Del("Version") }), status: 400, code: "ValidationError"},
		{name: "bad role arn", form: mutate(func(v url.Values) { v.Set("RoleArn", "analysts") }), status: 400, code: "InvalidParameterValue"},
		{name: "missing role arn", form: mutate(func(v url.Values) { v.Del("RoleArn") }), status: 400, code: "InvalidParameterValue"},
		{name: "short session name", form: mutate(func(v url.Values) { v.Set("RoleSessionName", "a") }), status: 400, code: "InvalidParameterValue"},
		{name: "session name with a space", form: mutate(func(v url.Values) { v.Set("RoleSessionName", "a b") }), status: 400, code: "InvalidParameterValue"},
		{name: "unknown role", form: mutate(func(v url.Values) { v.Set("RoleArn", roleARN("ghost")) }), status: 403, code: "AccessDenied"},
		{name: "role without trust", form: mutate(func(v url.Values) { v.Set("RoleArn", roleARN("closed")) }), status: 403, code: "AccessDenied"},
		{name: "trust names a provider that is not configured", form: mutate(func(v url.Values) { v.Set("RoleArn", roleARN("unknown-provider")) }), status: 403, code: "AccessDenied"},
		{name: "aws style role arn is accepted but the token lacks the group", form: mutate(func(v url.Values) {
			v.Set("RoleArn", "arn:aws:iam::123456789012:role/analysts")
			v.Set("WebIdentityToken", f.idp.token(t, map[string]any{"groups": []string{"ops"}}))
		}), status: 403, code: "AccessDenied"},
		{name: "claims that do not match", form: mutate(func(v url.Values) { v.Set("WebIdentityToken", f.idp.token(t, map[string]any{"groups": "ops"})) }), status: 403, code: "AccessDenied"},
		{name: "missing token", form: mutate(func(v url.Values) { v.Del("WebIdentityToken") }), status: 400, code: "InvalidIdentityToken"},
		{name: "garbage token", form: mutate(func(v url.Values) { v.Set("WebIdentityToken", "not.a.token") }), status: 400, code: "InvalidIdentityToken"},
		{name: "expired token", form: mutate(func(v url.Values) {
			v.Set("WebIdentityToken", f.idp.token(t, map[string]any{"exp": f.clock.now().Add(-2 * time.Minute).Unix()}))
		}), status: 400, code: "ExpiredToken"},
		{name: "wrong audience", form: mutate(func(v url.Values) { v.Set("WebIdentityToken", f.idp.token(t, map[string]any{"aud": "other"})) }), status: 400, code: "InvalidIdentityToken"},
		{name: "wrong issuer", form: mutate(func(v url.Values) {
			v.Set("WebIdentityToken", f.idp.token(t, map[string]any{"iss": "https://evil.example.com"}))
		}), status: 400, code: "InvalidIdentityToken"},
		{name: "token without subject", form: mutate(func(v url.Values) { v.Set("WebIdentityToken", f.idp.token(t, map[string]any{"sub": nil})) }), status: 400, code: "InvalidIdentityToken"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f.wantSTSError(t, tc.form, tc.status, tc.code)
		})
	}

	t.Run("a token for the right role is accepted", func(t *testing.T) {
		f.webIdentity(t, "analysts", f.idp.token(t, nil))
	})
}

func TestSTSParametersMayComeFromTheQueryString(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	form := webIdentityForm("analysts", f.idp.token(t, nil))
	body := url.Values{"WebIdentityToken": form["WebIdentityToken"]}
	form.Del("WebIdentityToken")

	resp, err := f.client.Post(f.url+"/?"+form.Encode(), stsFormType, strings.NewReader(body.Encode()))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, answer)
	}
}

func TestSTSRefusesTheTokenAndThePolicyInTheQueryString(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	for _, name := range []string{"WebIdentityToken", "Policy"} {
		form := webIdentityForm("analysts", f.idp.token(t, nil))
		form.Set("Policy", readAlphaPolicy)

		query := url.Values{name: {form.Get(name)}}
		form.Del(name)

		resp, err := f.client.Post(f.url+"/?"+query.Encode(), stsFormType, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		answer, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusBadRequest || decodeSTSError(t, answer).Code != "ValidationError" {
			t.Errorf("%s in the query string: %d %s, want 400 ValidationError", name, resp.StatusCode, answer)
		}
	}
}

func TestSTSRefusesOddBodies(t *testing.T) {
	f := newSTSFixture(t)

	post := func(contentType string, body []byte) int {
		resp, err := f.client.Post(f.url+"/", contentType, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	if got := post("application/json", []byte(`{"Action":"AssumeRole"}`)); got != http.StatusBadRequest {
		t.Errorf("JSON body = %d, want 400", got)
	}
	if got := post(stsFormType, bytes.Repeat([]byte("a"), stsMaxBodyBytes+1)); got != http.StatusBadRequest {
		t.Errorf("oversized body = %d, want 400", got)
	}
	if got := post(stsFormType, []byte("%zz")); got != http.StatusBadRequest {
		t.Errorf("undecodable body = %d, want 400", got)
	}
}

func TestSTSProviderDownReportsACommunicationError(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	f.idp.down.Store(true)

	f.wantSTSError(t, webIdentityForm("analysts", f.idp.token(t, nil)), http.StatusBadRequest, "IDPCommunicationError")
}

func TestSTSRateLimitsTheUnauthenticatedActionPerAddress(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	config.SetRateLimitForTest(true, 5, time.Minute)
	t.Cleanup(func() { config.SetRateLimitForTest(false, 100, time.Minute) })
	limited := &stsFixture{identityFixture: &identityFixture{startClockedServer(t, f.clock)}, clock: f.clock, idp: f.idp}

	var throttled int
	for range 8 {
		status, body := limited.postSTSFrom(t, webIdentityForm("analysts", f.idp.token(t, nil)), "10.9.9.9")
		if status == http.StatusTooManyRequests {
			throttled++
			if decodeSTSError(t, body).Code != "Throttling" {
				t.Errorf("throttled response = %s", body)
			}
		}
	}
	if throttled != 3 {
		t.Errorf("throttled %d of 8 requests with a limit of 5, want 3", throttled)
	}

	if status, body := limited.postSTSFrom(t, webIdentityForm("analysts", f.idp.token(t, nil)), "10.8.8.8"); status != http.StatusOK {
		t.Errorf("another address must not be throttled: %d %s", status, body)
	}
}

func TestSTSRateLimitsFailuresMoreStrictly(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	var throttled int
	for range stsFailuresPerWindow + 5 {
		status, _ := f.postSTSFrom(t, webIdentityForm("analysts", "bad.token.here"), "10.7.7.7")
		if status == http.StatusTooManyRequests {
			throttled++
		}
	}
	if throttled != 5 {
		t.Errorf("throttled %d requests after %d failures, want 5", throttled, stsFailuresPerWindow)
	}
}

func TestSTSSuccessfulRequestsDoNotCountAsFailures(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	for range stsFailuresPerWindow * 2 {
		if status, body := f.postSTSFrom(t, webIdentityForm("analysts", f.idp.token(t, nil)), "10.6.6.6"); status != http.StatusOK {
			t.Fatalf("successful requests must not be throttled as failures: %d %s", status, body)
		}
	}
}

func TestSTSRecordsAuditEventsWithoutSecrets(t *testing.T) {
	f := newSTSFixture(t)
	enableAuditLog(t)
	f.createRole(t, "creators", oidcTrustEntry(devClaims), document(allow(actions("s3:CreateBucket"), "arn:aws:s3:::team-*")))

	token := f.idp.token(t, nil)
	creds := f.webIdentity(t, "creators", token)
	f.postSTS(t, webIdentityForm("creators", "bad.token.here"))
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodPut, "/team-data", "", nil)

	events, err := audit.Tail(20)
	if err != nil {
		t.Fatalf("audit tail: %v", err)
	}
	encoded, _ := json.Marshal(events)
	log := string(encoded)

	for name, secret := range map[string]string{
		"web identity token": token,
		"secret key":         creds.key.SecretKey,
		"session token":      creds.token,
	} {
		if strings.Contains(log, secret) {
			t.Errorf("the audit trail holds the %s", name)
		}
	}

	byAction := map[string]audit.Event{}
	for _, ev := range events {
		byAction[ev.Action+"/"+ev.Result] = ev
	}

	issued := byAction["sts.assume_role_with_web_identity/success"]
	extra, _ := issued.Extra.(map[string]any)
	source, _ := extra["source"].(map[string]any)
	if issued.Actor != stsTestProvider+":alice-sub" || issued.Target != "creators" || extra["session_name"] != "alice-session" || extra["access_key_id"] != creds.key.AccessKeyID || source["provider"] != stsTestProvider || source["subject"] != "alice-sub" {
		t.Errorf("issuance event = %+v", issued)
	}
	if claims, _ := source["claims"].(map[string]any); claims["groups"] == nil {
		t.Errorf("the issuance event must name the claims that decided: %+v", source)
	}

	if refused := byAction["sts.assume_role_with_web_identity/error"]; refused.Error == "" || refused.Actor != anonymousActor {
		t.Errorf("refusal event = %+v", refused)
	}

	change := byAction["s3.bucket.create/success"]
	changeExtra, _ := change.Extra.(map[string]any)
	if change.Actor != creds.key.AccessKeyID || changeExtra["role"] != "creators" || changeExtra["session"] != "alice-session" {
		t.Errorf("bucket change by a session = %+v, want the role and session name", change)
	}
}

func TestSTSSessionsCannotReachAdminOnlyOperations(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "everything", oidcTrustEntry(devClaims), document(allow(actions("s3:*"), "*")))
	creds := f.webIdentity(t, "everything", f.idp.token(t, nil))

	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodPut, "/alpha/new.txt", "", []byte("x"))

	policyDoc := []byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/*"}]}`)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodPut, "/alpha", "policy=", policyDoc)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodDelete, "/alpha", "policy=", nil)

	pab := []byte(`<PublicAccessBlockConfiguration><BlockPublicAcls>true</BlockPublicAcls></PublicAccessBlockConfiguration>`)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodPut, "/alpha", "publicAccessBlock=", pab)

	seedLockedBucket(t, "govb")
	putLocked(t, f.s3TestServer, "/govb/k.txt", "GOVERNANCE", 24)
	head := f.as(t, f.key, http.MethodHead, "/govb/k.txt", "", nil, nil)
	head.Body.Close()
	version := head.Header.Get("x-amz-version-id")

	bypass := map[string]string{hdrBypassGovernanceRetention: "true"}
	resp := f.asSession(t, creds, http.MethodDelete, "/govb/k.txt", "versionId="+version, nil, bypass)
	resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		t.Error("a session bypassed Governance retention")
	}
	control := f.as(t, f.key, http.MethodDelete, "/govb/k.txt", "versionId="+version, nil, bypass)
	control.Body.Close()
	if control.StatusCode != http.StatusNoContent {
		t.Errorf("the control (an admin key) = %d, want 204: the test must be able to tell a bypass", control.StatusCode)
	}

	replica := f.asSession(t, creds, http.MethodPut, "/alpha/replica.txt", "", []byte("x"), replicaHeaders("v-9", "1000"))
	replica.Body.Close()
	if replica.Header.Get("x-amz-version-id") == "v-9" {
		t.Error("a session wrote a replica")
	}

	status, _ := f.signedSTS(t, creds.key, "sts", assumeRoleForm("everything"), map[string]string{headerSecurityToken: creds.token})
	if status != http.StatusForbidden {
		t.Errorf("a session called AssumeRole: %d", status)
	}
}

func TestSTSBucketPolicyPrincipalIsTheSessionAccessKey(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "nothing", oidcTrustEntry(devClaims), document(allow(actions("s3:ListBucket"), "arn:aws:s3:::alpha")))
	creds := f.webIdentity(t, "nothing", f.idp.token(t, nil))

	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)

	grant := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["` + creds.key.AccessKeyID + `"]},"Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/*"}]}`
	if resp := f.as(t, f.key, http.MethodPut, "/alpha", "policy=", []byte(grant), nil); resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("put bucket policy = %d", resp.StatusCode)
	}
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/doc.txt", "", nil)

	deny := `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/*"}]}`
	f.as(t, f.key, http.MethodPut, "/alpha", "policy=", []byte(deny), nil).Body.Close()
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/doc.txt", "", nil)
}

func TestSTSWebIdentityDoesNotRevealWhichRolesExist(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	f.createRole(t, "closed", nil, readAlphaPolicy)
	f.createRole(t, "users-only", []iam.TrustEntry{{Type: iam.TrustTypeUser, Name: "alice"}}, readAlphaPolicy)

	answer := func(role, token string) string {
		status, body := f.postSTS(t, webIdentityForm(role, token))
		decoded := decodeSTSError(t, body)
		return strings.Join([]string{http.StatusText(status), decoded.Code, decoded.Message}, "|")
	}

	t.Run("a bad token gets the same answer for every role", func(t *testing.T) {
		want := answer("analysts", "bad.token.here")
		for _, role := range []string{"ghost", "closed", "users-only"} {
			if got := answer(role, "bad.token.here"); got != want {
				t.Errorf("role %s: %q, want %q", role, got, want)
			}
		}
	})

	t.Run("a valid token gets the same refusal for every role it cannot assume", func(t *testing.T) {
		outsider := f.idp.token(t, map[string]any{"groups": []string{"ops"}})
		want := answer("analysts", outsider)
		if !strings.Contains(want, "AccessDenied") {
			t.Fatalf("control answer = %q, want AccessDenied", want)
		}
		for _, role := range []string{"ghost", "closed", "users-only"} {
			if got := answer(role, f.idp.token(t, nil)); got != want {
				t.Errorf("role %s: %q, want %q", role, got, want)
			}
		}
	})
}

func TestSTSAnAuthorizationHeaderDoesNotLiftTheLimits(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	junk := map[string]string{"Authorization": "AWS4-HMAC-SHA256 Credential=junk"}

	var throttled int
	for range stsFailuresPerWindow + 5 {
		resp := f.postSTSRaw(t, webIdentityForm("analysts", "bad.token.here"), "10.5.5.5", junk)
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			throttled++
		}
	}
	if throttled != 5 {
		t.Errorf("throttled %d requests after %d failures with a junk Authorization header, want 5", throttled, stsFailuresPerWindow)
	}
}

func TestSTSPerAddressLimitAppliesToRequestsWithAnAuthorizationHeader(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	config.SetRateLimitForTest(true, 5, time.Minute)
	t.Cleanup(func() { config.SetRateLimitForTest(false, 100, time.Minute) })
	limited := &stsFixture{identityFixture: &identityFixture{startClockedServer(t, f.clock)}, clock: f.clock, idp: f.idp}
	junk := map[string]string{"Authorization": "AWS4-HMAC-SHA256 Credential=junk"}

	var throttled int
	for range 8 {
		resp := limited.postSTSRaw(t, webIdentityForm("analysts", f.idp.token(t, nil)), "10.4.4.4", junk)
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			throttled++
		}
	}
	if throttled != 3 {
		t.Errorf("throttled %d of 8 requests with a limit of 5, want 3", throttled)
	}
}

func TestSTSResponsesAreNeverCached(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)

	issued := f.postSTSRaw(t, webIdentityForm("analysts", f.idp.token(t, nil)), "10.3.3.1", nil)
	refused := f.postSTSRaw(t, webIdentityForm("analysts", "bad.token.here"), "10.3.3.2", nil)

	config.SetRateLimitForTest(true, 1, time.Minute)
	t.Cleanup(func() { config.SetRateLimitForTest(false, 100, time.Minute) })
	limited := &stsFixture{identityFixture: &identityFixture{startClockedServer(t, f.clock)}, clock: f.clock, idp: f.idp}
	limited.postSTSRaw(t, webIdentityForm("analysts", "bad.token.here"), "10.3.3.3", nil).Body.Close()
	throttled := limited.postSTSRaw(t, webIdentityForm("analysts", "bad.token.here"), "10.3.3.3", nil)

	for name, resp := range map[string]*http.Response{"issued": issued, "refused": refused, "throttled": throttled} {
		resp.Body.Close()
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, got)
		}
		if got := resp.Header.Get("Pragma"); got != "no-cache" {
			t.Errorf("%s: Pragma = %q, want no-cache", name, got)
		}
	}
	if issued.StatusCode != http.StatusOK || refused.StatusCode != http.StatusBadRequest || throttled.StatusCode != http.StatusTooManyRequests {
		t.Errorf("statuses = %d, %d, %d", issued.StatusCode, refused.StatusCode, throttled.StatusCode)
	}
}

func TestSTSAuditNeverHoldsUnvalidatedInput(t *testing.T) {
	f := newSTSFixture(t)
	enableAuditLog(t)

	noise := strings.Repeat("Z", 12<<10)
	form := webIdentityForm("analysts", "bad.token.here")
	form.Set("RoleArn", "arn:hangar:iam:::role/"+noise)
	form.Set("RoleSessionName", noise)
	f.postSTS(t, form)

	form.Set("RoleArn", roleARN("ghost"+noise))
	form.Set("RoleSessionName", "valid-name")
	f.postSTS(t, form)

	events, err := audit.Tail(10)
	if err != nil || len(events) == 0 {
		t.Fatalf("audit tail: %v, %d events", err, len(events))
	}
	for _, ev := range events {
		encoded, _ := json.Marshal(ev)
		if len(encoded) > 2<<10 || strings.Contains(string(encoded), noise[:200]) {
			t.Errorf("an audit event holds attacker data: %d bytes", len(encoded))
		}
	}
}

func TestSTSFaultOfLimitExceeded(t *testing.T) {
	fault := faultOf(fmt.Errorf("issue: %w", sts.ErrLimitExceeded))
	if fault.status != http.StatusBadRequest || fault.code != "LimitExceeded" {
		t.Errorf("fault = %+v, want 400 LimitExceeded", fault)
	}
}

func TestSTSLegacyKeyWithTheSessionPrefixStaysUsable(t *testing.T) {
	f := newSTSFixture(t)

	legacy := &auth.S3Key{
		AccessKeyID: auth.SessionKeyPrefix + "LEGACYKEY0123456",
		SecretKey:   "legacy-secret-key-material-0123456789",
		Permissions: []string{auth.PermAdmin},
		Buckets:     []string{},
		CreatedAt:   f.clock.now().UnixMilli(),
	}
	stored, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := database.LocalStore().Put([]byte("s3key:"+legacy.AccessKeyID), stored); err != nil {
		t.Fatalf("store key: %v", err)
	}

	resp := f.as(t, legacy, http.MethodGet, "/", "", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("a stored key whose id starts with %s = %d, want 200", auth.SessionKeyPrefix, resp.StatusCode)
	}

	unknown := &auth.S3Key{AccessKeyID: auth.SessionKeyPrefix + "UNKNOWNKEY012345", SecretKey: "whatever-secret-0123456789"}
	if got := s3ErrorCode(t, f.as(t, unknown, http.MethodGet, "/", "", nil, nil)); got != "InvalidAccessKeyId" {
		t.Errorf("an unknown key with the session prefix = %s, want InvalidAccessKeyId", got)
	}
}

func TestSTSPublicBucketPolicyReachesASessionLikeAnAnonymousCaller(t *testing.T) {
	f := newSTSFixture(t)
	f.createRole(t, "readers", oidcTrustEntry(devClaims), readAlphaPolicy)

	public := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/*"}]}`
	f.as(t, f.key, http.MethodPut, "/alpha", "policy=", []byte(public), nil).Body.Close()
	for _, path := range []string{"/alpha/allowed/doc.txt", "/alpha/omitted/doc.txt", "/alpha/secret/doc.txt"} {
		f.as(t, f.key, http.MethodPut, path, "", []byte("x"), nil).Body.Close()
	}

	form := webIdentityForm("readers", f.idp.token(t, nil))
	form.Set("Policy", document(
		allow(actions("s3:GetObject"), "arn:aws:s3:::alpha/allowed/*"),
		deny(actions("s3:GetObject"), "arn:aws:s3:::alpha/secret/*"),
	))
	creds := f.webIdentityWith(t, form)

	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/allowed/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusOK, http.MethodGet, "/alpha/omitted/doc.txt", "", nil)
	f.wantSessionStatus(t, creds, http.StatusForbidden, http.MethodGet, "/alpha/secret/doc.txt", "", nil)

	anonymous, err := f.client.Get(f.url + "/alpha/omitted/doc.txt")
	if err != nil {
		t.Fatalf("anonymous get: %v", err)
	}
	anonymous.Body.Close()
	if anonymous.StatusCode != http.StatusOK {
		t.Errorf("the control (an anonymous read) = %d: the bucket policy must be public", anonymous.StatusCode)
	}
}
