package backend

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/service/sse/kes"
	"github.com/anclavehq/hangar/internal/service/sse/vault"
)

const requestTimeout = 10 * time.Second

func FromConfig(cfg config.KMSConfig) (sse.Backend, error) {
	switch cfg.Backend {
	case config.KMSBackendLocal:
		return sse.LocalBackend{DefaultKey: cfg.DefaultKey}, nil
	case config.KMSBackendVault:
		return openVault(cfg)
	case config.KMSBackendKES:
		return openKES(cfg)
	}
	return nil, fmt.Errorf("kms: unknown backend %q", cfg.Backend)
}

func openVault(cfg config.KMSConfig) (sse.Backend, error) {
	v := cfg.Vault

	tlsConfig, err := clientTLS(v.CAFile, "", "")
	if err != nil {
		return nil, fmt.Errorf("kms vault: %w", err)
	}

	var auth vault.Auth
	switch v.Auth {
	case config.VaultAuthToken:
		auth = vault.StaticToken(os.Getenv(v.TokenEnv))
	case config.VaultAuthAppRole:
		auth = &vault.AppRole{Mount: v.AppRoleMount, RoleID: os.Getenv(v.RoleIDEnv), SecretID: os.Getenv(v.SecretIDEnv)}
	default:
		return nil, fmt.Errorf("kms vault: unknown auth %q", v.Auth)
	}

	return vault.New(vault.Config{
		Endpoint:   v.Endpoint,
		Mount:      v.Mount,
		Namespace:  v.Namespace,
		DefaultKey: cfg.DefaultKey,
		Auth:       auth,
		HTTPClient: httpClient(tlsConfig),
	})
}

func openKES(cfg config.KMSConfig) (sse.Backend, error) {
	k := cfg.KES

	tlsConfig, err := clientTLS(k.CAFile, k.CertFile, k.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("kms kes: %w", err)
	}

	return kes.New(kes.Config{Endpoint: k.Endpoint, DefaultKey: cfg.DefaultKey, HTTPClient: httpClient(tlsConfig)})
}

func clientTLS(caFile, certFile, keyFile string) (*tls.Config, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}

	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read ca file: %w", err)
		}

		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca file %s holds no PEM certificate", caFile)
		}
		tlsConfig.RootCAs = pool
	}

	if certFile != "" || keyFile != "" {
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{pair}
	}

	return tlsConfig, nil
}

func httpClient(tlsConfig *tls.Config) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return &http.Client{Transport: transport, Timeout: requestTimeout}
}
