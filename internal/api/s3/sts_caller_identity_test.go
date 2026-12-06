package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
)

type callerIdentityXML struct {
	XMLName   xml.Name `xml:"GetCallerIdentityResponse"`
	UserID    string   `xml:"GetCallerIdentityResult>UserId"`
	Account   string   `xml:"GetCallerIdentityResult>Account"`
	Arn       string   `xml:"GetCallerIdentityResult>Arn"`
	RequestID string   `xml:"ResponseMetadata>RequestId"`
}

func callerIdentityForm() url.Values {
	return url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"}}
}

func (f *stsFixture) callerIdentity(t *testing.T, key *auth.S3Key, headers map[string]string) callerIdentityXML {
	t.Helper()

	status, body := f.signedSTS(t, key, "sts", callerIdentityForm(), headers)
	if status != http.StatusOK {
		t.Fatalf("GetCallerIdentity = %d: %s", status, body)
	}

	var out callerIdentityXML
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode response: %v: %s", err, body)
	}
	return out
}

func (f *stsFixture) wantCallerIdentityError(t *testing.T, key *auth.S3Key, service string, headers map[string]string, status int, code string) {
	t.Helper()

	got, body := f.signedSTS(t, key, service, callerIdentityForm(), headers)
	if got != status || decodeSTSError(t, body).Code != code {
		t.Errorf("GetCallerIdentity = %d %s, want %d %s", got, body, status, code)
	}
}

func wantCallerIdentity(t *testing.T, got callerIdentityXML, userID, arn string) {
	t.Helper()

	if got.UserID != userID || got.Arn != arn || got.Account != "" {
		t.Errorf("caller = {UserId %q, Account %q, Arn %q}, want {%q, \"\", %q}", got.UserID, got.Account, got.Arn, userID, arn)
	}
	if got.RequestID == "" {
		t.Error("the response carries no request id")
	}
}

func TestSTSGetCallerIdentityNamesEveryKindOfCaller(t *testing.T) {
	f := newSTSFixture(t)
	alice := f.userKey(t, "alice")
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	f.createRole(t, "deployers", []iam.TrustEntry{{Type: iam.TrustTypeUser, Name: "alice"}}, readAlphaPolicy)

	t.Run("a legacy key", func(t *testing.T) {
		got := f.callerIdentity(t, f.key, nil)
		wantCallerIdentity(t, got, f.key.AccessKeyID, "arn:hangar:iam:::key/"+f.key.AccessKeyID)
	})

	t.Run("an IAM user key", func(t *testing.T) {
		got := f.callerIdentity(t, alice, nil)
		wantCallerIdentity(t, got, "alice", "arn:hangar:iam:::user/alice")
	})

	t.Run("a web identity session", func(t *testing.T) {
		creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))
		got := f.callerIdentity(t, creds.key, map[string]string{headerSecurityToken: creds.token})
		wantCallerIdentity(t, got, creds.key.AccessKeyID+":alice-session", "arn:hangar:sts:::assumed-role/analysts/alice-session")
	})

	t.Run("an AssumeRole session", func(t *testing.T) {
		creds := f.assumeRoleAs(t, alice, "deployers")
		got := f.callerIdentity(t, creds.key, map[string]string{headerSecurityToken: creds.token})
		wantCallerIdentity(t, got, creds.key.AccessKeyID+":alice-session", "arn:hangar:sts:::assumed-role/deployers/alice-session")
	})
}

func TestSTSGetCallerIdentityRefusesBadCredentials(t *testing.T) {
	f := newSTSFixture(t)
	alice := f.userKey(t, "alice")
	f.createRole(t, "analysts", oidcTrustEntry(devClaims), readAlphaPolicy)
	f.createRole(t, "deployers", []iam.TrustEntry{{Type: iam.TrustTypeUser, Name: "alice"}}, readAlphaPolicy)
	creds := f.webIdentity(t, "analysts", f.idp.token(t, nil))
	aliceSession := f.assumeRoleAs(t, alice, "deployers")

	t.Run("a session without its token", func(t *testing.T) {
		f.wantCallerIdentityError(t, creds.key, "sts", nil, http.StatusBadRequest, "InvalidToken")
	})

	t.Run("a session with a wrong token", func(t *testing.T) {
		f.wantCallerIdentityError(t, creds.key, "sts", map[string]string{headerSecurityToken: creds.token + "x"}, http.StatusBadRequest, "InvalidToken")
	})

	t.Run("a legacy key with a token", func(t *testing.T) {
		f.wantCallerIdentityError(t, f.key, "sts", map[string]string{headerSecurityToken: creds.token}, http.StatusBadRequest, "InvalidToken")
	})

	t.Run("a request signed for s3", func(t *testing.T) {
		f.wantCallerIdentityError(t, alice, "s3", nil, http.StatusBadRequest, "IncompleteSignature")
	})

	t.Run("an unsigned request", func(t *testing.T) {
		f.wantSTSError(t, callerIdentityForm(), http.StatusBadRequest, "IncompleteSignature")
	})

	t.Run("a presigned request", func(t *testing.T) {
		query := "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=" + url.QueryEscape(alice.AccessKeyID+"/20260101/us-east-1/sts/aws4_request") +
			"&X-Amz-Date=20260101T000000Z&X-Amz-Expires=300&X-Amz-SignedHeaders=host&X-Amz-Signature=00"
		resp, err := f.client.Post(f.url+"/?"+query, stsFormType, strings.NewReader(callerIdentityForm().Encode()))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()

		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusBadRequest || decodeSTSError(t, body).Code != "IncompleteSignature" {
			t.Errorf("presigned GetCallerIdentity = %d %s, want 400 IncompleteSignature", resp.StatusCode, body)
		}
	})

	t.Run("a disabled user and its session", func(t *testing.T) {
		if _, err := iam.SetUserDisabled("alice", true); err != nil {
			t.Fatalf("disable: %v", err)
		}
		f.wantCallerIdentityError(t, alice, "sts", nil, http.StatusForbidden, "AccessDenied")
		f.wantCallerIdentityError(t, aliceSession.key, "sts", map[string]string{headerSecurityToken: aliceSession.token}, http.StatusForbidden, "AccessDenied")
	})

	t.Run("an expired session", func(t *testing.T) {
		f.advance(2 * time.Hour)
		f.wantCallerIdentityError(t, creds.key, "sts", map[string]string{headerSecurityToken: creds.token}, http.StatusBadRequest, "ExpiredToken")
	})
}

func TestSTSGetCallerIdentityAnswersNotFoundWhenSTSIsDisabled(t *testing.T) {
	f := newSTSFixture(t)
	alice := f.userKey(t, "alice")

	config.SetSTSForTest(false)
	off := startClockedServer(t, f.clock)
	disabled := &stsFixture{identityFixture: &identityFixture{off}, clock: f.clock, idp: f.idp}

	for name, key := range map[string]*auth.S3Key{"legacy key": f.key, "user key": alice} {
		if status, body := disabled.signedSTS(t, key, "sts", callerIdentityForm(), nil); status != http.StatusNotFound {
			t.Errorf("%s with STS disabled = %d %s, want 404", name, status, body)
		}
	}
}
