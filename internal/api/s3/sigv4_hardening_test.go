package s3

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	hardeningAccessKey = "AKHARDEN"
	hardeningSecret    = "hardening-secret"
	hardeningAmzDate   = "20260515T120000Z"
	hardeningRegion    = "us-east-1"
)

func hardeningLookup(string) (string, error) { return hardeningSecret, nil }

func hardeningNow(t *testing.T) time.Time {
	t.Helper()
	now, err := time.Parse("20060102T150405Z", hardeningAmzDate)
	if err != nil {
		t.Fatalf("parse now: %v", err)
	}
	return now
}

func headerSignedRequest(t *testing.T, scopeDate string, signed []string, signedValues, unsignedValues map[string]string) *Request {
	t.Helper()

	headers := http.Header{}
	headers.Set("Host", "example.com")
	headers.Set("X-Amz-Date", hardeningAmzDate)
	headers.Set("X-Amz-Content-Sha256", emptyStringSHA256)
	for k, v := range signedValues {
		headers.Set(k, v)
	}

	r := &Request{Method: http.MethodPut, Path: "/b/k", Headers: headers}
	cr, joined, err := CanonicalRequest(r, signed, emptyStringSHA256)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	sts := StringToSign(hardeningAmzDate, scopeDate, hardeningRegion, "s3", sha256Hex(cr))
	sig := Sign(sts, DeriveSigningKey(hardeningSecret, scopeDate, hardeningRegion, "s3"))

	headers.Set(headerAuthorization, "AWS4-HMAC-SHA256 Credential="+hardeningAccessKey+"/"+scopeDate+"/"+hardeningRegion+"/s3/aws4_request, "+
		"SignedHeaders="+joined+", Signature="+sig)

	for k, v := range unsignedValues {
		headers.Set(k, v)
	}

	return r
}

func TestVerifyHeaderAuthHardening(t *testing.T) {
	base := []string{"host", "x-amz-content-sha256", "x-amz-date"}

	tests := []struct {
		name      string
		scopeDate string
		signed    []string
		values    map[string]string
		unsigned  map[string]string
		wantErr   error
	}{
		{name: "all amz headers signed", scopeDate: "20260515", signed: append(base, "x-amz-acl"), values: map[string]string{"x-amz-acl": "private"}},
		{name: "unsigned amz header rejected", scopeDate: "20260515", signed: base, unsigned: map[string]string{"x-amz-acl": "public-read"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned copy source rejected", scopeDate: "20260515", signed: base, unsigned: map[string]string{"x-amz-copy-source": "/other/secret"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "signed security token accepted", scopeDate: "20260515", signed: append(base, "x-amz-security-token"), values: map[string]string{"x-amz-security-token": "tok"}},
		{name: "unsigned security token rejected", scopeDate: "20260515", signed: base, unsigned: map[string]string{"X-Amz-Security-Token": "tok"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned non amz header allowed", scopeDate: "20260515", signed: base, unsigned: map[string]string{"User-Agent": "test"}},
		{name: "host not signed", scopeDate: "20260515", signed: []string{"x-amz-content-sha256", "x-amz-date"}, wantErr: ErrSigV4HostNotSigned},
		{name: "scope date differs from request date", scopeDate: "20260514", signed: base, wantErr: ErrSigV4ScopeDate},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := headerSignedRequest(t, tc.scopeDate, tc.signed, tc.values, tc.unsigned)

			_, err := Verify(r, hardeningLookup, hardeningNow(t))
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}
		})
	}
}

func presignedRequest(t *testing.T, scopeDate string, signed []string, signedValues, unsignedValues map[string]string) *Request {
	t.Helper()

	headers := http.Header{}
	headers.Set("Host", "example.com")
	for k, v := range signedValues {
		headers.Set(k, v)
	}

	q := url.Values{}
	q.Set("X-Amz-Algorithm", signingAlgorithm)
	q.Set("X-Amz-Credential", hardeningAccessKey+"/"+scopeDate+"/"+hardeningRegion+"/s3/aws4_request")
	q.Set("X-Amz-Date", hardeningAmzDate)
	q.Set("X-Amz-Expires", "300")
	q.Set("X-Amz-SignedHeaders", strings.Join(signed, ";"))

	r := &Request{Method: http.MethodPut, Path: "/b/k", RawQuery: q.Encode(), Headers: headers}
	cr, _, err := CanonicalRequest(r, signed, PayloadUnsigned)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	sts := StringToSign(hardeningAmzDate, scopeDate, hardeningRegion, "s3", sha256Hex(cr))
	q.Set("X-Amz-Signature", Sign(sts, DeriveSigningKey(hardeningSecret, scopeDate, hardeningRegion, "s3")))
	r.RawQuery = q.Encode()

	for k, v := range unsignedValues {
		headers.Set(k, v)
	}

	return r
}

func TestVerifyPresignedHardening(t *testing.T) {
	tests := []struct {
		name      string
		scopeDate string
		signed    []string
		values    map[string]string
		unsigned  map[string]string
		wantErr   error
	}{
		{name: "host only", scopeDate: "20260515", signed: []string{"host"}},
		{name: "signed sse header accepted", scopeDate: "20260515", signed: []string{"host", "x-amz-server-side-encryption"}, values: map[string]string{"x-amz-server-side-encryption": "AES256"}},
		{name: "unsigned non sensitive amz header allowed", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"x-amz-meta-note": "hi"}},
		{name: "unsigned copy source rejected", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"x-amz-copy-source": "/other/secret"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned bypass governance rejected", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"x-amz-bypass-governance-retention": "true"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned object lock rejected", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"x-amz-object-lock-mode": "GOVERNANCE"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned sse customer key rejected", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"x-amz-server-side-encryption-customer-key": "abc"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned acl rejected", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"x-amz-acl": "public-read"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "unsigned replica header rejected", scopeDate: "20260515", signed: []string{"host"}, unsigned: map[string]string{"X-Hangar-Replica": "true"}, wantErr: ErrSigV4UnsignedHeaders},
		{name: "host not signed", scopeDate: "20260515", signed: []string{"x-amz-meta-note"}, values: map[string]string{"x-amz-meta-note": "hi"}, wantErr: ErrSigV4HostNotSigned},
		{name: "scope date differs from request date", scopeDate: "20260516", signed: []string{"host"}, wantErr: ErrSigV4ScopeDate},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := presignedRequest(t, tc.scopeDate, tc.signed, tc.values, tc.unsigned)

			_, err := Verify(r, hardeningLookup, hardeningNow(t))
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}
		})
	}
}

func TestSigningServiceScopes(t *testing.T) {
	base := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	signedFor := func(service string) *Request {
		return resignedWithService(t, headerSignedRequest(t, "20260515", base, nil, nil), service)
	}

	tests := []struct {
		name    string
		verify  func(*Request, SecretLookup, time.Time) (*AuthHeader, error)
		service string
		wantErr bool
	}{
		{name: "s3 scope on the S3 verifier", verify: Verify, service: "s3"},
		{name: "sts scope on the S3 verifier", verify: Verify, service: "sts", wantErr: true},
		{name: "sts scope on the STS verifier", verify: VerifySTS, service: "sts"},
		{name: "s3 scope on the STS verifier", verify: VerifySTS, service: "s3", wantErr: true},
		{name: "another scope on the STS verifier", verify: VerifySTS, service: "ec2", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.verify(signedFor(tc.service), hardeningLookup, hardeningNow(t))
			if tc.wantErr && !errors.Is(err, ErrSigV4Malformed) {
				t.Fatalf("err = %v, want ErrSigV4Malformed", err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestSTSVerifierRefusesPresignedRequests(t *testing.T) {
	r := presignedRequest(t, "20260515", []string{"host"}, map[string]string{"host": "example.com"}, nil)

	if _, err := VerifySTS(r, hardeningLookup, hardeningNow(t)); !errors.Is(err, ErrSigV4Malformed) {
		t.Fatalf("err = %v, want ErrSigV4Malformed", err)
	}
}

// resignedWithService signs the request again for the given service scope.
func resignedWithService(t *testing.T, r *Request, service string) *Request {
	t.Helper()

	signedList := "host;x-amz-content-sha256;x-amz-date"
	cr, _, err := CanonicalRequest(r, strings.Split(signedList, ";"), emptyStringSHA256)
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	sig := Sign(StringToSign(hardeningAmzDate, "20260515", hardeningRegion, service, sha256Hex(cr)), DeriveSigningKey(hardeningSecret, "20260515", hardeningRegion, service))

	r.Headers.Set(headerAuthorization, "AWS4-HMAC-SHA256 Credential="+hardeningAccessKey+"/20260515/"+hardeningRegion+"/"+service+"/aws4_request, SignedHeaders="+signedList+", Signature="+sig)
	return r
}

func TestSigningKeyCacheSkipsLongRegions(t *testing.T) {
	region := strings.Repeat("r", cachedRegionMaxBytes+1)
	key := DeriveSigningKey(hardeningSecret, "20260515", region, "s3")
	if !slices.Equal(key, deriveSigningKey(hardeningSecret, "20260515", region, "s3")) {
		t.Fatal("the key of a long region is wrong")
	}

	signingKeysMu.RLock()
	defer signingKeysMu.RUnlock()
	for scope := range signingKeys {
		if scope.region == region {
			t.Fatal("the cache keeps a long region")
		}
	}
}
