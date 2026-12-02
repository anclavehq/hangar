package config

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

const (
	AlgRS256 = "RS256"
	AlgES256 = "ES256"
	AlgEdDSA = "EdDSA"
)

var defaultOIDCAlgorithms = []string{AlgRS256, AlgES256, AlgEdDSA}

type STSConfig struct {
	Enabled bool              `toml:"enabled"`
	OIDC    []STSOIDCProvider `toml:"oidc"`
}

type STSOIDCProvider struct {
	Name       string   `toml:"name"`
	Issuer     string   `toml:"issuer"`
	Audiences  []string `toml:"audiences"`
	JWKSURL    string   `toml:"jwks_url"`
	Algorithms []string `toml:"algorithms"`
}

func STSEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.STS.Enabled
}

func STSOIDCProviders() []STSOIDCProvider {
	mu.RLock()
	defer mu.RUnlock()

	providers := make([]STSOIDCProvider, len(c.STS.OIDC))
	for i, p := range c.STS.OIDC {
		p.Audiences = slices.Clone(p.Audiences)
		p.Algorithms = slices.Clone(p.Algorithms)
		providers[i] = p
	}
	return providers
}

func SetSTSForTest(enabled bool, providers ...STSOIDCProvider) {
	mu.Lock()
	defer mu.Unlock()
	c.STS.Enabled = enabled
	c.STS.OIDC = providers
}

func validateSTS(cfg *serverConfig) error {
	seen := map[string]bool{}

	for i := range cfg.STS.OIDC {
		p := &cfg.STS.OIDC[i]

		if !notifyTargetIDPattern.MatchString(p.Name) {
			return fmt.Errorf("sts.oidc[%d].name %q must be 1 to 64 letters, digits, '-' or '_'", i, p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("sts.oidc[%d].name %q is used by another provider", i, p.Name)
		}
		seen[p.Name] = true

		if err := ValidateOIDCURL(p.Issuer); err != nil {
			return fmt.Errorf("sts.oidc[%d].issuer: %w", i, err)
		}
		if p.JWKSURL != "" {
			if err := ValidateOIDCURL(p.JWKSURL); err != nil {
				return fmt.Errorf("sts.oidc[%d].jwks_url: %w", i, err)
			}
		}

		if err := validateOIDCAudiences(p.Audiences); err != nil {
			return fmt.Errorf("sts.oidc[%d].audiences: %w", i, err)
		}
		if err := validateOIDCAlgorithms(p); err != nil {
			return fmt.Errorf("sts.oidc[%d].algorithms: %w", i, err)
		}
	}
	return nil
}

// ValidateOIDCURL accepts https URLs, and http only toward a loopback host so that tests and
// local development need no certificate.
func ValidateOIDCURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q is not a valid URL: %w", raw, err)
	}
	if u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%q must be an absolute URL without credentials or fragment", raw)
	}

	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("%q must use https (http is accepted only for a loopback host)", raw)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateOIDCAudiences(audiences []string) error {
	if len(audiences) == 0 {
		return fmt.Errorf("at least one audience is required")
	}
	for _, a := range audiences {
		if a == "" {
			return fmt.Errorf("an audience must not be empty")
		}
	}
	return nil
}

func validateOIDCAlgorithms(p *STSOIDCProvider) error {
	if len(p.Algorithms) == 0 {
		p.Algorithms = slices.Clone(defaultOIDCAlgorithms)
		return nil
	}
	for _, alg := range p.Algorithms {
		if !slices.Contains(defaultOIDCAlgorithms, alg) {
			return fmt.Errorf("%q is not supported: use %s", alg, strings.Join(defaultOIDCAlgorithms, ", "))
		}
	}
	return nil
}
