package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/config"
)

const (
	fetchTimeout  = 5 * time.Second
	maxFetchBody  = 1 << 20
	maxRedirects  = 3
	refreshFloor  = time.Minute
	keySetMaxAge  = time.Hour
	discoveryPath = "/.well-known/openid-configuration"
)

// Provider is the trust anchor of one identity provider, taken from the operator configuration.
type Provider struct {
	Name       string
	Issuer     string
	Audiences  []string
	JWKSURL    string
	Algorithms []string
}

// Verifier validates the tokens of one provider and owns the cache of its signing keys.
type Verifier struct {
	provider Provider
	client   *http.Client
	now      func() time.Time

	mu        sync.RWMutex
	keys      map[string]jwk
	refreshed time.Time

	fetchMu   sync.Mutex
	attempted time.Time
	lastErr   error
	jwksURL   string
}

func NewVerifier(provider Provider, client *http.Client, now func() time.Time) *Verifier {
	return &Verifier{provider: provider, client: client, now: now, jwksURL: provider.JWKSURL}
}

// NewHTTPClient returns the client that fetches provider documents: short timeout, and
// redirects only within the host first asked.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout: fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Host != via[0].URL.Host {
				return fmt.Errorf("redirect to another host %q refused", req.URL.Host)
			}
			return config.ValidateOIDCURL(req.URL.String())
		},
	}
}

func (v *Verifier) Provider() Provider {
	return v.provider
}

// Verify validates a raw token. Claims are trusted only after the signature checks out; the issuer
// is compared before it so a token of another provider never triggers a key fetch.
func (v *Verifier) Verify(ctx context.Context, raw string) (*Token, error) {
	token, err := parseToken(raw)
	if err != nil {
		return nil, err
	}

	alg := token.header.Alg
	if !supportedAlgorithms[alg] || !slices.Contains(v.provider.Algorithms, alg) {
		return nil, fmt.Errorf("%w: %q", ErrAlgorithmNotAllowed, alg)
	}

	if iss, _ := token.claims["iss"].(string); iss != v.provider.Issuer {
		return nil, ErrWrongIssuer
	}

	key, err := v.keyFor(ctx, token.header.Kid)
	if err != nil {
		return nil, err
	}
	if key.alg != "" && key.alg != alg {
		return nil, fmt.Errorf("%w: key is bound to %s", ErrAlgorithmNotAllowed, key.alg)
	}
	if !verifySignature(alg, key.key, token.signingInput, token.signature) {
		return nil, ErrBadSignature
	}

	return checkClaims(token.claims, v.provider.Issuer, v.provider.Audiences, v.now())
}

func (v *Verifier) keyFor(ctx context.Context, kid string) (jwk, error) {
	key, found, fresh := v.cached(kid)
	if found && fresh {
		return key, nil
	}

	refreshErr := v.refresh(ctx)

	if key, found, _ = v.cached(kid); found {
		return key, nil
	}
	if v.empty() {
		return jwk{}, unavailable(refreshErr)
	}
	return jwk{}, ErrUnknownKey
}

func unavailable(cause error) error {
	if cause == nil {
		return ErrProviderUnavailable
	}
	return fmt.Errorf("%w: %w", ErrProviderUnavailable, cause)
}

func (v *Verifier) cached(kid string) (key jwk, found, fresh bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	key, found = v.keys[kid]
	return key, found, v.now().Sub(v.refreshed) < keySetMaxAge
}

func (v *Verifier) empty() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return len(v.keys) == 0
}

// refresh fetches the key set at most once per refreshFloor, whatever the outcome, so that tokens
// with unknown key ids cannot turn this server into a request amplifier. A failed refresh keeps
// the keys already cached.
func (v *Verifier) refresh(ctx context.Context) error {
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()

	now := v.now()
	if !v.attempted.IsZero() && now.Sub(v.attempted) < refreshFloor {
		return v.lastErr
	}
	v.attempted = now

	keys, err := v.fetchKeys(ctx)
	v.lastErr = err
	if err != nil {
		return err
	}

	v.mu.Lock()
	v.keys, v.refreshed = keys, now
	v.mu.Unlock()
	return nil
}

func (v *Verifier) fetchKeys(ctx context.Context) (map[string]jwk, error) {
	if v.jwksURL == "" {
		discovered, err := v.discoverJWKSURL(ctx)
		if err != nil {
			return nil, err
		}
		v.jwksURL = discovered
	}

	raw, err := v.get(ctx, v.jwksURL)
	if err != nil {
		return nil, fmt.Errorf("fetch key set of provider %s: %w", v.provider.Name, err)
	}
	return parseJWKS(raw)
}

func (v *Verifier) discoverJWKSURL(ctx context.Context) (string, error) {
	raw, err := v.get(ctx, strings.TrimSuffix(v.provider.Issuer, "/")+discoveryPath)
	if err != nil {
		return "", fmt.Errorf("discover provider %s: %w", v.provider.Name, err)
	}

	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("discover provider %s: %w", v.provider.Name, err)
	}

	if doc.Issuer != v.provider.Issuer {
		return "", fmt.Errorf("discover provider %s: document names issuer %q", v.provider.Name, doc.Issuer)
	}
	if err := config.ValidateOIDCURL(doc.JWKSURI); err != nil {
		return "", fmt.Errorf("discover provider %s: jwks_uri: %w", v.provider.Name, err)
	}
	if !sameOrigin(doc.JWKSURI, v.provider.Issuer) {
		return "", fmt.Errorf("discover provider %s: jwks_uri %q is not on the issuer host: set jwks_url to trust it", v.provider.Name, doc.JWKSURI)
	}
	return doc.JWKSURI, nil
}

func sameOrigin(a, b string) bool {
	left, errLeft := url.Parse(a)
	right, errRight := url.Parse(b)
	return errLeft == nil && errRight == nil && left.Scheme == right.Scheme && strings.EqualFold(left.Host, right.Host)
}

func (v *Verifier) get(ctx context.Context, url string) ([]byte, error) {
	if err := config.ValidateOIDCURL(url); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := v.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("request %s: status %d", url, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBody+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", url, err)
	}
	if len(body) > maxFetchBody {
		return nil, fmt.Errorf("response of %s exceeds %d bytes", url, maxFetchBody)
	}
	return body, nil
}
