package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
)

var testNow = time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type signingKey struct {
	kid  string
	alg  string
	priv crypto.Signer
}

func newRSAKey(t testing.TB, kid string) signingKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return signingKey{kid: kid, alg: config.AlgRS256, priv: priv}
}

func newECKey(t testing.TB, kid string) signingKey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ec key: %v", err)
	}
	return signingKey{kid: kid, alg: config.AlgES256, priv: priv}
}

func newEdKey(t testing.TB, kid string) signingKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	return signingKey{kid: kid, alg: config.AlgEdDSA, priv: priv}
}

func b64(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func (k signingKey) jwk() map[string]string {
	switch pub := k.priv.Public().(type) {
	case *rsa.PublicKey:
		return map[string]string{"kty": "RSA", "kid": k.kid, "use": "sig", "n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes())}
	case *ecdsa.PublicKey:
		point, err := pub.Bytes()
		if err != nil {
			panic(err)
		}
		return map[string]string{"kty": "EC", "kid": k.kid, "use": "sig", "crv": "P-256", "x": b64(point[1:33]), "y": b64(point[33:])}
	default:
		return map[string]string{"kty": "OKP", "kid": k.kid, "use": "sig", "crv": "Ed25519", "x": b64(pub.(ed25519.PublicKey))}
	}
}

func (k signingKey) sign(t testing.TB, signingInput string) []byte {
	t.Helper()
	switch priv := k.priv.(type) {
	case *rsa.PrivateKey:
		digest := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatalf("rsa sign: %v", err)
		}
		return sig
	case *ecdsa.PrivateKey:
		digest := sha256.Sum256([]byte(signingInput))
		r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatalf("ecdsa sign: %v", err)
		}
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	default:
		return ed25519.Sign(priv.(ed25519.PrivateKey), []byte(signingInput))
	}
}

type fakeIdP struct {
	t      testing.TB
	server *httptest.Server
	clock  *testClock

	mu   sync.Mutex
	keys []signingKey

	down         atomic.Bool
	jwksHits     atomic.Int32
	discoveryHit atomic.Int32
	jwksBody     func() []byte
	redirect     string
	jwksURI      string
}

func newFakeIdP(t testing.TB, keys ...signingKey) *fakeIdP {
	t.Helper()
	idp := &fakeIdP{t: t, keys: keys, clock: &testClock{now: testNow}}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", idp.handleDiscovery)
	mux.HandleFunc("/jwks", idp.handleJWKS)
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (i *fakeIdP) issuer() string { return i.server.URL }

func (i *fakeIdP) setKeys(keys ...signingKey) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys = keys
}

func (i *fakeIdP) handleDiscovery(w http.ResponseWriter, _ *http.Request) {
	i.discoveryHit.Add(1)
	if i.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	jwksURI := i.jwksURI
	if jwksURI == "" {
		jwksURI = i.issuer() + "/jwks"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.issuer(), "jwks_uri": jwksURI})
}

func (i *fakeIdP) handleJWKS(w http.ResponseWriter, r *http.Request) {
	i.jwksHits.Add(1)
	if i.redirect != "" {
		http.Redirect(w, r, i.redirect, http.StatusFound)
		return
	}
	if i.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if i.jwksBody != nil {
		_, _ = w.Write(i.jwksBody())
		return
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	entries := make([]map[string]string, len(i.keys))
	for n, k := range i.keys {
		entries[n] = k.jwk()
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": entries})
}

func (i *fakeIdP) provider() Provider {
	return Provider{
		Name:       "idp",
		Issuer:     i.issuer(),
		Audiences:  []string{"hangar"},
		Algorithms: []string{config.AlgRS256, config.AlgES256, config.AlgEdDSA},
	}
}

func (i *fakeIdP) verifier() *Verifier {
	return NewVerifier(i.provider(), NewHTTPClient(), i.clock.Now)
}

func (i *fakeIdP) claims(overrides map[string]any) map[string]any {
	claims := map[string]any{
		"iss": i.issuer(),
		"sub": "user-1",
		"aud": "hangar",
		"exp": testNow.Add(time.Hour).Unix(),
		"iat": testNow.Unix(),
	}
	for name, value := range overrides {
		if value == nil {
			delete(claims, name)
			continue
		}
		claims[name] = value
	}
	return claims
}

func mintToken(t testing.TB, key signingKey, alg string, header map[string]any, claims map[string]any) string {
	t.Helper()
	h := map[string]any{"alg": alg, "kid": key.kid, "typ": "JWT"}
	for name, value := range header {
		h[name] = value
	}

	headerJSON, _ := json.Marshal(h)
	claimsJSON, _ := json.Marshal(claims)
	signingInput := b64(headerJSON) + "." + b64(claimsJSON)
	return signingInput + "." + b64(key.sign(t, signingInput))
}

func (k signingKey) token(t testing.TB, claims map[string]any) string {
	return mintToken(t, k, k.alg, nil, claims)
}

func hmacToken(t testing.TB, secret []byte, kid string, claims map[string]any) string {
	t.Helper()
	headerJSON, _ := json.Marshal(map[string]any{"alg": "HS256", "kid": kid})
	claimsJSON, _ := json.Marshal(claims)
	signingInput := b64(headerJSON) + "." + b64(claimsJSON)

	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(signingInput))
	return signingInput + "." + b64(mac.Sum(nil))
}
