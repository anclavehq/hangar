package backend

import (
	"bytes"
	"context"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/service/sse/kes/kestest"
	"github.com/anclavehq/hangar/internal/service/sse/vault/vaulttest"
)

func vaultConfig(endpoint, caFile, auth string) config.KMSConfig {
	return config.KMSConfig{
		Backend:    config.KMSBackendVault,
		DefaultKey: "hangar-default",
		Vault: config.KMSVaultConfig{
			Endpoint: endpoint, Mount: vaulttest.Mount, Auth: auth, CAFile: caFile,
			TokenEnv: "TEST_VAULT_TOKEN", RoleIDEnv: "TEST_VAULT_ROLE", SecretIDEnv: "TEST_VAULT_SECRET",
		},
	}
}

func TestFromConfig(t *testing.T) {
	tests := []struct {
		name     string
		config   func(t *testing.T) config.KMSConfig
		wantName string
	}{
		{name: "local", wantName: sse.LocalBackendName, config: func(t *testing.T) config.KMSConfig {
			return config.KMSConfig{Backend: config.KMSBackendLocal, DefaultKey: "hangar-default"}
		}},
		{name: "vault token over tls with custom ca", wantName: "vault", config: func(t *testing.T) config.KMSConfig {
			srv, caFile := vaulttest.NewTLSServer(t)
			t.Setenv("TEST_VAULT_TOKEN", vaulttest.RootToken)
			return vaultConfig(srv.URL, caFile, config.VaultAuthToken)
		}},
		{name: "vault approle", wantName: "vault", config: func(t *testing.T) config.KMSConfig {
			srv := vaulttest.NewServer(t)
			t.Setenv("TEST_VAULT_ROLE", vaulttest.RoleID)
			t.Setenv("TEST_VAULT_SECRET", vaulttest.SecretID)
			return vaultConfig(srv.URL, "", config.VaultAuthAppRole)
		}},
		{name: "kes mtls", wantName: "kes", config: func(t *testing.T) config.KMSConfig {
			srv := kestest.NewServer(t)
			return config.KMSConfig{
				Backend:    config.KMSBackendKES,
				DefaultKey: "hangar-default",
				KES:        config.KMSKESConfig{Endpoint: srv.URL, CertFile: srv.CertFile, KeyFile: srv.KeyFile, CAFile: srv.CAFile},
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := FromConfig(tt.config(t))
			if err != nil {
				t.Fatalf("from config: %v", err)
			}
			if b.Name() != tt.wantName || b.DefaultKeyID() != "hangar-default" {
				t.Fatalf("backend=%s default=%s", b.Name(), b.DefaultKeyID())
			}
			if tt.wantName == sse.LocalBackendName {
				return
			}

			ctx := context.Background()
			dk, err := b.GenerateDataKey(ctx, b.DefaultKeyID(), []byte("ctx"))
			if err != nil {
				t.Fatalf("generate through the configured transport: %v", err)
			}
			plain, err := b.Decrypt(ctx, b.DefaultKeyID(), dk.Sealed, []byte("ctx"))
			if err != nil || !bytes.Equal(plain, dk.Plaintext) {
				t.Fatalf("decrypt: %v", err)
			}
		})
	}
}

func TestFromConfigRejectsBadTLSMaterial(t *testing.T) {
	srv := kestest.NewServer(t)

	tests := []struct {
		name string
		kes  config.KMSKESConfig
	}{
		{name: "key file missing", kes: config.KMSKESConfig{Endpoint: srv.URL, CertFile: srv.CertFile, KeyFile: srv.CertFile + ".missing"}},
		{name: "ca file not pem", kes: config.KMSKESConfig{Endpoint: srv.URL, CertFile: srv.CertFile, KeyFile: srv.KeyFile, CAFile: srv.KeyFile}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := FromConfig(config.KMSConfig{Backend: config.KMSBackendKES, DefaultKey: "k", KES: tt.kes}); err == nil {
				t.Fatal("bad tls material accepted")
			}
		})
	}
}
