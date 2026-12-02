package oidc

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func verify(t *testing.T, v *Verifier, token string) (*Token, error) {
	t.Helper()
	return v.Verify(context.Background(), token)
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

func TestVerifyAcceptsEveryAlgorithm(t *testing.T) {
	for _, key := range []signingKey{newRSAKey(t, "rsa-1"), newECKey(t, "ec-1"), newEdKey(t, "ed-1")} {
		t.Run(key.alg, func(t *testing.T) {
			idp := newFakeIdP(t, key)

			token, err := verify(t, idp.verifier(), key.token(t, idp.claims(map[string]any{"email": "a@example.com"})))
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if token.Subject != "user-1" || token.Audience != "hangar" || token.Claims["email"] != "a@example.com" {
				t.Fatalf("token = %+v", token)
			}
		})
	}
}

func TestVerifyUsesExplicitJWKSURLWithoutDiscovery(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	provider := idp.provider()
	provider.JWKSURL = idp.issuer() + "/jwks"
	v := NewVerifier(provider, NewHTTPClient(), idp.clock.Now)

	if _, err := verify(t, v, key.token(t, idp.claims(nil))); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if idp.discoveryHit.Load() != 0 {
		t.Errorf("discovery was fetched %d times with an explicit jwks_url", idp.discoveryHit.Load())
	}
}

func TestVerifyRefusesADiscoveredJWKSURLOnAnotherHost(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	idp.jwksURI = "https://keys.attacker.example/jwks"

	_, err := verify(t, idp.verifier(), key.token(t, idp.claims(nil)))
	if err == nil || !strings.Contains(err.Error(), "jwks_uri") {
		t.Fatalf("error = %v, want a refusal of the jwks_uri", err)
	}
	if idp.jwksHits.Load() != 0 {
		t.Errorf("the key set was fetched %d times from the discovered address", idp.jwksHits.Load())
	}
}

func TestVerifyAcceptsAnExplicitJWKSURLOnAnotherHost(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	keyHost := newFakeIdP(t, key)
	idp := newFakeIdP(t)
	idp.jwksURI = keyHost.issuer() + "/jwks"

	provider := idp.provider()
	provider.JWKSURL = keyHost.issuer() + "/jwks"
	v := NewVerifier(provider, NewHTTPClient(), idp.clock.Now)

	if _, err := verify(t, v, key.token(t, idp.claims(nil))); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestVerifyAudience(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	tests := []struct {
		name string
		aud  any
		want error
	}{
		{name: "string", aud: "hangar"},
		{name: "array containing it", aud: []string{"other", "hangar"}},
		{name: "other string", aud: "other", want: ErrWrongAudience},
		{name: "array without it", aud: []string{"a", "b"}, want: ErrWrongAudience},
		{name: "missing", aud: nil, want: ErrWrongAudience},
		{name: "empty array", aud: []string{}, want: ErrWrongAudience},
		{name: "number", aud: 5, want: ErrWrongAudience},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := verify(t, idp.verifier(), key.token(t, idp.claims(map[string]any{"aud": tc.aud})))
			if tc.want == nil && err != nil {
				t.Fatalf("verify: %v", err)
			}
			if tc.want != nil {
				wantErr(t, err, tc.want)
			}
		})
	}
}

func TestVerifyRejectsBadClaims(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	now := testNow.Unix()

	tests := []struct {
		name      string
		overrides map[string]any
		want      error
	}{
		{name: "wrong issuer", overrides: map[string]any{"iss": "https://evil.example.com"}, want: ErrWrongIssuer},
		{name: "missing issuer", overrides: map[string]any{"iss": nil}, want: ErrWrongIssuer},
		{name: "expired beyond leeway", overrides: map[string]any{"exp": now - 61}, want: ErrTokenExpired},
		{name: "expired within leeway", overrides: map[string]any{"exp": now - 30}},
		{name: "missing exp", overrides: map[string]any{"exp": nil}, want: ErrMissingClaim},
		{name: "exp as string", overrides: map[string]any{"exp": "9999999999"}, want: ErrMissingClaim},
		{name: "exp out of range", overrides: map[string]any{"exp": 1e30}, want: ErrMissingClaim},
		{name: "nbf in the future", overrides: map[string]any{"nbf": now + 120}, want: ErrTokenNotYetValid},
		{name: "nbf within leeway", overrides: map[string]any{"nbf": now + 30}},
		{name: "iat in the future", overrides: map[string]any{"iat": now + 120}, want: ErrTokenNotYetValid},
		{name: "far future exp", overrides: map[string]any{"exp": int64(1) << 35}},
		{name: "far future nbf", overrides: map[string]any{"nbf": int64(1) << 35}, want: ErrTokenNotYetValid},
		{name: "far future iat", overrides: map[string]any{"iat": int64(1) << 35}, want: ErrTokenNotYetValid},
		{name: "missing subject", overrides: map[string]any{"sub": nil}, want: ErrMissingClaim},
		{name: "empty subject", overrides: map[string]any{"sub": ""}, want: ErrMissingClaim},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := verify(t, idp.verifier(), key.token(t, idp.claims(tc.overrides)))
			if tc.want == nil && err != nil {
				t.Fatalf("verify: %v", err)
			}
			if tc.want != nil {
				wantErr(t, err, tc.want)
			}
		})
	}
}

func TestVerifyWrongIssuerNeverFetchesKeys(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	_, err := verify(t, idp.verifier(), key.token(t, idp.claims(map[string]any{"iss": "https://other.example.com"})))

	wantErr(t, err, ErrWrongIssuer)
	if idp.discoveryHit.Load()+idp.jwksHits.Load() != 0 {
		t.Errorf("a token of another issuer caused %d fetches", idp.discoveryHit.Load()+idp.jwksHits.Load())
	}
}

func TestVerifyRejectsAlgorithmNone(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	for _, alg := range []string{"none", "None", "NONE"} {
		headerJSON := `{"alg":"` + alg + `","kid":"rsa-1"}`
		claimsJSON := `{"iss":"` + idp.issuer() + `","sub":"u","aud":"hangar","exp":` + "9999999999" + `}`
		unsigned := b64([]byte(headerJSON)) + "." + b64([]byte(claimsJSON)) + "."

		_, err := verify(t, idp.verifier(), unsigned)
		if err == nil {
			t.Fatalf("alg %s without signature was accepted", alg)
		}

		_, err = verify(t, idp.verifier(), unsigned+b64([]byte("x")))
		wantErr(t, err, ErrAlgorithmNotAllowed)
	}
}

func TestVerifyRejectsHMACKeyConfusion(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	der, err := x509.MarshalPKIXPublicKey(key.priv.Public())
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	token := hmacToken(t, der, "rsa-1", idp.claims(nil))

	_, err = verify(t, idp.verifier(), token)
	wantErr(t, err, ErrAlgorithmNotAllowed)

	provider := idp.provider()
	provider.Algorithms = append(provider.Algorithms, "HS256")
	_, err = verify(t, NewVerifier(provider, NewHTTPClient(), idp.clock.Now), token)
	wantErr(t, err, ErrAlgorithmNotAllowed)
}

func TestVerifyHonorsProviderAlgorithmList(t *testing.T) {
	key := newECKey(t, "ec-1")
	idp := newFakeIdP(t, key)

	provider := idp.provider()
	provider.Algorithms = []string{"RS256"}

	_, err := verify(t, NewVerifier(provider, NewHTTPClient(), idp.clock.Now), key.token(t, idp.claims(nil)))
	wantErr(t, err, ErrAlgorithmNotAllowed)
}

func TestVerifyRejectsAlgorithmAndKeyTypeMismatch(t *testing.T) {
	rsaKey := newRSAKey(t, "k1")
	idp := newFakeIdP(t, rsaKey)

	token := mintToken(t, rsaKey, "ES256", nil, idp.claims(nil))
	_, err := verify(t, idp.verifier(), token)
	wantErr(t, err, ErrBadSignature)
}

func TestVerifyRejectsTamperedToken(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	token := key.token(t, idp.claims(nil))
	parts := strings.Split(token, ".")

	forged := b64([]byte(`{"iss":"` + idp.issuer() + `","sub":"admin","aud":"hangar","exp":9999999999}`))
	tests := map[string]string{
		"claims replaced":   parts[0] + "." + forged + "." + parts[2],
		"signature flipped": parts[0] + "." + parts[1] + "." + b64(append([]byte{0}, make([]byte, 255)...)),
		"signature of other key": func() string {
			other := newRSAKey(t, "rsa-1")
			return other.token(t, idp.claims(nil))
		}(),
	}
	for name, tampered := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := verify(t, idp.verifier(), tampered)
			wantErr(t, err, ErrBadSignature)
		})
	}
}

func TestVerifyRejectsMalformedTokens(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	valid := key.token(t, idp.claims(nil))
	parts := strings.Split(valid, ".")

	tests := map[string]string{
		"empty":             "",
		"one segment":       "abc",
		"two segments":      parts[0] + "." + parts[1],
		"four segments":     valid + ".extra",
		"padded segment":    parts[0] + "=." + parts[1] + "." + parts[2],
		"standard base64":   parts[0] + "." + parts[1] + "+." + parts[2],
		"header not json":   b64([]byte("not json")) + "." + parts[1] + "." + parts[2],
		"claims not object": parts[0] + "." + b64([]byte(`"str"`)) + "." + parts[2],
		"empty signature":   parts[0] + "." + parts[1] + ".",
		"critical header":   mintToken(t, key, "RS256", map[string]any{"crit": []string{"exp"}}, idp.claims(nil)),
		"whitespace":        " " + valid,
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := verify(t, idp.verifier(), token)
			wantErr(t, err, ErrMalformedToken)
		})
	}
}

func TestVerifyRejectsOversizedToken(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	token := key.token(t, idp.claims(map[string]any{"padding": strings.Repeat("a", maxTokenBytes)}))
	if len(token) <= maxTokenBytes {
		t.Fatalf("test token is only %d bytes", len(token))
	}

	_, err := verify(t, idp.verifier(), token)
	wantErr(t, err, ErrMalformedToken)
}

func TestVerifyRequiresAKeyID(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	_, err := verify(t, idp.verifier(), mintToken(t, key, "RS256", map[string]any{"kid": ""}, idp.claims(nil)))
	wantErr(t, err, ErrUnknownKey)
}

func TestVerifyKeyRotation(t *testing.T) {
	oldKey := newRSAKey(t, "old")
	idp := newFakeIdP(t, oldKey)
	v := idp.verifier()

	if _, err := verify(t, v, oldKey.token(t, idp.claims(nil))); err != nil {
		t.Fatalf("verify with the first key: %v", err)
	}

	newKey := newRSAKey(t, "new")
	idp.setKeys(oldKey, newKey)

	_, err := verify(t, v, newKey.token(t, idp.claims(nil)))
	wantErr(t, err, ErrUnknownKey)

	idp.clock.Advance(refreshFloor + time.Second)
	claims := idp.claims(map[string]any{"exp": idp.clock.Now().Add(time.Hour).Unix(), "iat": nil})
	if _, err := verify(t, v, newKey.token(t, claims)); err != nil {
		t.Fatalf("verify with the rotated key after the refresh floor: %v", err)
	}
}

func TestVerifyRefetchFloor(t *testing.T) {
	known := newRSAKey(t, "known")
	idp := newFakeIdP(t, known)
	v := idp.verifier()
	stranger := newRSAKey(t, "stranger")

	if _, err := verify(t, v, known.token(t, idp.claims(nil))); err != nil {
		t.Fatalf("prime the cache: %v", err)
	}
	if hits := idp.jwksHits.Load(); hits != 1 {
		t.Fatalf("jwks hits after priming = %d, want 1", hits)
	}

	for range 50 {
		_, err := verify(t, v, stranger.token(t, idp.claims(nil)))
		wantErr(t, err, ErrUnknownKey)
	}
	if hits := idp.jwksHits.Load(); hits != 1 {
		t.Fatalf("unknown kids caused %d key set fetches inside the floor, want none beyond the first", hits)
	}

	idp.clock.Advance(refreshFloor + time.Second)
	claims := idp.claims(map[string]any{"exp": idp.clock.Now().Add(time.Hour).Unix(), "iat": nil})
	for range 50 {
		_, err := verify(t, v, stranger.token(t, claims))
		wantErr(t, err, ErrUnknownKey)
	}
	if hits := idp.jwksHits.Load(); hits != 2 {
		t.Fatalf("jwks hits after the floor elapsed = %d, want exactly one more fetch", hits)
	}
}

func TestVerifyServesCachedKeysWhenProviderIsDown(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	v := idp.verifier()

	if _, err := verify(t, v, key.token(t, idp.claims(nil))); err != nil {
		t.Fatalf("prime the cache: %v", err)
	}

	idp.down.Store(true)
	idp.clock.Advance(keySetMaxAge + time.Minute)
	claims := idp.claims(map[string]any{"exp": idp.clock.Now().Add(time.Hour).Unix(), "iat": nil})

	if _, err := verify(t, v, key.token(t, claims)); err != nil {
		t.Fatalf("verify with the provider down and a stale cache: %v", err)
	}
	if idp.jwksHits.Load() < 2 {
		t.Error("the stale cache was not refreshed")
	}
}

func TestVerifyReportsUnavailableProviderWithoutCache(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	idp.down.Store(true)

	_, err := verify(t, idp.verifier(), key.token(t, idp.claims(nil)))
	wantErr(t, err, ErrProviderUnavailable)
}

func TestFetchRejectsOversizedKeySet(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	idp.jwksBody = func() []byte { return []byte(`{"keys":[],"pad":"` + strings.Repeat("a", maxFetchBody) + `"}`) }

	_, err := verify(t, idp.verifier(), key.token(t, idp.claims(nil)))
	wantErr(t, err, ErrProviderUnavailable)
}

func TestFetchRejectsDiscoveryOfAnotherIssuer(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)

	provider := idp.provider()
	provider.Issuer = idp.issuer() + "/"
	v := NewVerifier(provider, NewHTTPClient(), idp.clock.Now)
	claims := idp.claims(map[string]any{"iss": provider.Issuer})

	_, err := verify(t, v, key.token(t, claims))
	wantErr(t, err, ErrProviderUnavailable)
}

func TestKeySetSkipsUnusableKeys(t *testing.T) {
	good := newECKey(t, "good")
	idp := newFakeIdP(t, good)
	goodJSON, _ := json.Marshal(good.jwk())
	idp.jwksBody = func() []byte {
		return []byte(`{"keys":[` + string(goodJSON) + `,
			{"kty":"RSA","kid":"weak","use":"sig","n":"AQAB","e":"AQAB"},
			{"kty":"oct","kid":"secret","k":"AAAA"},
			{"kty":"RSA","kid":"enc","use":"enc","n":"AQAB","e":"AQAB"},
			{"kty":"EC","kid":"offcurve","crv":"P-256","x":"` + b64(make([]byte, 32)) + `","y":"` + b64(make([]byte, 32)) + `"},
			{"kty":"EC","kid":"nokid2","crv":"P-384","x":"AA","y":"AA"}
		]}`)
	}

	if _, err := verify(t, idp.verifier(), good.token(t, idp.claims(nil))); err != nil {
		t.Fatalf("verify with the usable key: %v", err)
	}

	keys, err := parseJWKS(idp.jwksBody())
	if err != nil || len(keys) != 1 {
		t.Fatalf("parseJWKS kept %d keys (err %v), want only the good one", len(keys), err)
	}
}

func TestRedirectsStayOnTheSameHost(t *testing.T) {
	key := newRSAKey(t, "rsa-1")
	idp := newFakeIdP(t, key)
	other := newFakeIdP(t, key)

	idp.redirect = other.issuer() + "/jwks"

	provider := idp.provider()
	provider.JWKSURL = idp.issuer() + "/jwks"
	v := NewVerifier(provider, NewHTTPClient(), idp.clock.Now)

	_, err := verify(t, v, key.token(t, idp.claims(nil)))
	wantErr(t, err, ErrProviderUnavailable)
	if other.jwksHits.Load() != 0 {
		t.Error("the redirect to another host was followed")
	}
}
