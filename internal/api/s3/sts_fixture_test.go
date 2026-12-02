package s3

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/testutil"
)

const (
	stsTestProvider = "kc"
	stsTestAudience = "hangar"
	stsFormType     = "application/x-www-form-urlencoded"
)

var stsStart = time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)

type stsClock struct{ unixNano atomic.Int64 }

func newSTSClock() *stsClock {
	c := &stsClock{}
	c.set(stsStart)
	return c
}

func (c *stsClock) now() time.Time  { return time.Unix(0, c.unixNano.Load()).UTC() }
func (c *stsClock) set(t time.Time) { c.unixNano.Store(t.UnixNano()) }

var (
	idpKeyOnce sync.Once
	idpKey     *rsa.PrivateKey
)

func sharedIdPKey(t testing.TB) *rsa.PrivateKey {
	t.Helper()
	idpKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate idp key: %v", err)
		}
		idpKey = key
	})
	return idpKey
}

// stsIdP is a fake OpenID Connect provider: discovery, a key set and signed tokens.
type stsIdP struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	clock  *stsClock
	down   atomic.Bool
	hits   atomic.Int32
}

func newSTSIdP(t testing.TB, clock *stsClock) *stsIdP {
	t.Helper()
	idp := &stsIdP{key: sharedIdPKey(t), clock: clock}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		idp.hits.Add(1)
		if idp.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": idp.server.URL, "jwks_uri": idp.server.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		idp.hits.Add(1)
		if idp.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		pub := idp.key.PublicKey
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	})

	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (i *stsIdP) provider() config.STSOIDCProvider {
	return config.STSOIDCProvider{
		Name:       stsTestProvider,
		Issuer:     i.server.URL,
		Audiences:  []string{stsTestAudience},
		Algorithms: []string{config.AlgRS256, config.AlgES256, config.AlgEdDSA},
	}
}

// token signs a token of user "alice-sub" in group dev; overrides replace or, with nil, drop claims.
func (i *stsIdP) token(t testing.TB, overrides map[string]any) string {
	t.Helper()

	now := i.clock.now()
	claims := map[string]any{
		"iss":    i.server.URL,
		"sub":    "alice-sub",
		"aud":    stsTestAudience,
		"exp":    now.Add(time.Hour).Unix(),
		"iat":    now.Unix(),
		"email":  "alice@example.com",
		"groups": []string{"dev", "staff"},
	}
	for name, value := range overrides {
		if value == nil {
			delete(claims, name)
			continue
		}
		claims[name] = value
	}

	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)

	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, i.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature)
}

type stsFixture struct {
	*identityFixture
	clock  *stsClock
	idp    *stsIdP
	nextIP atomic.Int32
}

// newSTSFixture starts an S3 server with STS enabled, one OIDC provider and a controllable clock.
func newSTSFixture(t *testing.T) *stsFixture {
	t.Helper()
	testutil.SetupServer(t)

	clock := newSTSClock()
	idp := newSTSIdP(t, clock)

	config.SetSTSForTest(true, idp.provider())
	config.SetTrustedProxiesForTest([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})
	t.Cleanup(func() {
		config.SetSTSForTest(false)
		config.SetTrustedProxiesForTest(nil)
	})

	server := startClockedServer(t, clock)
	return &stsFixture{identityFixture: seedIdentityFixture(t, server), clock: clock, idp: idp}
}

func startClockedServer(t *testing.T, clock *stsClock) *s3TestServer {
	t.Helper()

	app := NewRouter(clock.now)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- app.Listener(ln) }()
	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(5 * time.Second)
		<-serveErr
	})

	admin, err := auth.CreateS3Key([]string{auth.PermAdmin}, nil)
	if err != nil {
		t.Fatalf("create s3 key: %v", err)
	}

	s := &s3TestServer{app: app, url: "http://" + ln.Addr().String(), host: ln.Addr().String(), now: clock.now(), key: admin}
	s.client = &http.Client{Timeout: 10 * time.Second, Transport: &resigningTransport{server: s, base: http.DefaultTransport}}
	return s
}

func (f *stsFixture) advance(d time.Duration) {
	f.clock.set(f.clock.now().Add(d))
	f.s3TestServer.now = f.clock.now()
}

func (f *stsFixture) createRole(t *testing.T, name string, trust []iam.TrustEntry, documents ...string) {
	t.Helper()

	if _, err := iam.CreateRole(name, 0); err != nil {
		t.Fatalf("create role %s: %v", name, err)
	}
	for i, doc := range documents {
		policyName := fmt.Sprintf("%s-policy-%d", name, i)
		if _, err := iam.CreatePolicy(policyName, []byte(doc)); err != nil {
			t.Fatalf("create policy %s: %v", policyName, err)
		}
		if _, err := iam.AttachRolePolicy(name, policyName); err != nil {
			t.Fatalf("attach %s: %v", policyName, err)
		}
	}
	if _, err := iam.SetRoleTrust(name, trust); err != nil {
		t.Fatalf("set trust of %s: %v", name, err)
	}
}

func oidcTrustEntry(claims map[string][]string) []iam.TrustEntry {
	return []iam.TrustEntry{{Type: iam.TrustTypeOIDC, Provider: stsTestProvider, Claims: claims}}
}

func roleARN(name string) string { return "arn:hangar:iam:::role/" + name }

type issuedXML struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type assumedUserXML struct {
	AssumedRoleID string `xml:"AssumedRoleId"`
	Arn           string `xml:"Arn"`
}

type webIdentityXML struct {
	Credentials issuedXML      `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
	User        assumedUserXML `xml:"AssumeRoleWithWebIdentityResult>AssumedRoleUser"`
	Subject     string         `xml:"AssumeRoleWithWebIdentityResult>SubjectFromWebIdentityToken"`
	Audience    string         `xml:"AssumeRoleWithWebIdentityResult>Audience"`
	Provider    string         `xml:"AssumeRoleWithWebIdentityResult>Provider"`
	RequestID   string         `xml:"ResponseMetadata>RequestId"`
}

type assumeRoleXML struct {
	Credentials issuedXML      `xml:"AssumeRoleResult>Credentials"`
	User        assumedUserXML `xml:"AssumeRoleResult>AssumedRoleUser"`
}

type stsErrorXML struct {
	Type      string `xml:"Error>Type"`
	Code      string `xml:"Error>Code"`
	Message   string `xml:"Error>Message"`
	RequestID string `xml:"RequestId"`
}

// sessionCreds are the credentials an STS call returned.
type sessionCreds struct {
	key   *auth.S3Key
	token string
}

func credsOf(issued issuedXML) sessionCreds {
	return sessionCreds{key: &auth.S3Key{AccessKeyID: issued.AccessKeyID, SecretKey: issued.SecretAccessKey}, token: issued.SessionToken}
}

func webIdentityForm(role, token string) url.Values {
	return url.Values{
		"Action":           {"AssumeRoleWithWebIdentity"},
		"Version":          {"2011-06-15"},
		"RoleArn":          {roleARN(role)},
		"RoleSessionName":  {"alice-session"},
		"WebIdentityToken": {token},
	}
}

func assumeRoleForm(role string) url.Values {
	return url.Values{
		"Action":          {"AssumeRole"},
		"Version":         {"2011-06-15"},
		"RoleArn":         {roleARN(role)},
		"RoleSessionName": {"alice-session"},
	}
}

// postSTS sends a form to the STS endpoint without credentials, from a new client address each
// time so that the per-address limits do not couple the cases of a test.
func (f *stsFixture) postSTS(t *testing.T, form url.Values) (int, []byte) {
	t.Helper()
	return f.postSTSFrom(t, form, fmt.Sprintf("10.1.%d.1", f.nextIP.Add(1)))
}

func (f *stsFixture) postSTSFrom(t *testing.T, form url.Values, clientIP string) (int, []byte) {
	t.Helper()

	resp := f.postSTSRaw(t, form, clientIP, nil)
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func (f *stsFixture) postSTSRaw(t *testing.T, form url.Values, clientIP string, headers map[string]string) *http.Response {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, f.url+"/", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", stsFormType)
	req.Header.Set("X-Forwarded-For", clientIP)
	for name, value := range headers {
		req.Header.Set(name, value)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("post sts: %v", err)
	}
	return resp
}

func (f *stsFixture) webIdentity(t *testing.T, role, token string) sessionCreds {
	t.Helper()
	return f.webIdentityWith(t, webIdentityForm(role, token))
}

func (f *stsFixture) webIdentityWith(t *testing.T, form url.Values) sessionCreds {
	t.Helper()

	status, body := f.postSTS(t, form)
	if status != http.StatusOK {
		t.Fatalf("AssumeRoleWithWebIdentity = %d: %s", status, body)
	}

	var out webIdentityXML
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode response: %v: %s", err, body)
	}
	return credsOf(out.Credentials)
}

func decodeSTSError(t *testing.T, body []byte) stsErrorXML {
	t.Helper()

	var out stsErrorXML
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode error response: %v: %s", err, body)
	}
	return out
}

func (f *stsFixture) wantSTSError(t *testing.T, form url.Values, status int, code string) {
	t.Helper()

	got, body := f.postSTS(t, form)
	if got != status || decodeSTSError(t, body).Code != code {
		t.Errorf("sts %s = %d %s, want %d %s", form.Get("Action"), got, body, status, code)
	}
}

// signedSTS sends an AssumeRole form signed the way the AWS SDKs sign it: service sts, the payload
// hash in the canonical request but not in a header.
func (f *stsFixture) signedSTS(t *testing.T, key *auth.S3Key, service string, form url.Values, extraHeaders map[string]string) (int, []byte) {
	t.Helper()

	body := form.Encode()
	amzDate := f.clock.now().Format("20060102T150405Z")
	date := amzDate[:8]

	headers := http.Header{}
	headers.Set("Host", f.host)
	headers.Set("Content-Type", stsFormType)
	headers.Set("X-Amz-Date", amzDate)
	signed := []string{"content-type", "host", "x-amz-date"}
	for name, value := range extraHeaders {
		headers.Set(name, value)
		signed = append(signed, strings.ToLower(name))
	}

	canonical, signedList, err := CanonicalRequest(&Request{Method: http.MethodPost, Path: "/", Headers: headers}, signed, sha256Hex(body))
	if err != nil {
		t.Fatalf("canonical request: %v", err)
	}
	signature := Sign(StringToSign(amzDate, date, "us-east-1", service, sha256Hex(canonical)), DeriveSigningKey(key.SecretKey, date, "us-east-1", service))

	req, err := http.NewRequest(http.MethodPost, f.url+"/", bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for name, values := range headers {
		req.Header[name] = values
	}
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s/us-east-1/%s/aws4_request, SignedHeaders=%s, Signature=%s", key.AccessKeyID, date, service, signedList, signature))

	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("signed sts: %v", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, respBody
}

func (f *stsFixture) assumeRoleAs(t *testing.T, key *auth.S3Key, role string) sessionCreds {
	t.Helper()

	status, body := f.signedSTS(t, key, "sts", assumeRoleForm(role), nil)
	if status != http.StatusOK {
		t.Fatalf("AssumeRole = %d: %s", status, body)
	}

	var out assumeRoleXML
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode response: %v: %s", err, body)
	}
	return credsOf(out.Credentials)
}

func (f *stsFixture) asSession(t *testing.T, creds sessionCreds, method, path, query string, body []byte, headers map[string]string) *http.Response {
	t.Helper()

	merged := map[string]string{headerSecurityToken: creds.token}
	for name, value := range headers {
		merged[name] = value
	}
	return f.as(t, creds.key, method, path, query, body, merged)
}

func (f *stsFixture) sessionStatus(t *testing.T, creds sessionCreds, method, path, query string, body []byte) int {
	t.Helper()

	resp := f.asSession(t, creds, method, path, query, body, nil)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func (f *stsFixture) wantSessionStatus(t *testing.T, creds sessionCreds, want int, method, path, query string, body []byte) {
	t.Helper()

	if got := f.sessionStatus(t, creds, method, path, query, body); got != want {
		t.Errorf("%s %s?%s with a session = %d, want %d", method, path, query, got, want)
	}
}

func s3ErrorCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()

	var out ErrorXML
	if err := xml.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode s3 error: %v", err)
	}
	return out.Code
}

// stsScopedGetStatus sends an S3 request signed with the sts scope, which only the STS endpoint accepts.
func stsScopedGetStatus(t *testing.T, f *stsFixture, key *auth.S3Key, path string) int {
	t.Helper()

	amzDate := f.clock.now().Format("20060102T150405Z")
	date := amzDate[:8]

	headers := http.Header{}
	headers.Set("Host", f.host)
	headers.Set("X-Amz-Date", amzDate)
	headers.Set("X-Amz-Content-Sha256", emptyStringSHA256)

	canonical, signedList, err := CanonicalRequest(&Request{Method: http.MethodGet, Path: path, Headers: headers}, []string{"host", "x-amz-content-sha256", "x-amz-date"}, emptyStringSHA256)
	if err != nil {
		t.Fatalf("canonical request: %v", err)
	}
	signature := Sign(StringToSign(amzDate, date, "us-east-1", "sts", sha256Hex(canonical)), DeriveSigningKey(key.SecretKey, date, "us-east-1", "sts"))

	req, _ := http.NewRequest(http.MethodGet, f.url+path, nil)
	for name, values := range headers {
		req.Header[name] = values
	}
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s/us-east-1/sts/aws4_request, SignedHeaders=%s, Signature=%s", key.AccessKeyID, date, signedList, signature))

	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}
