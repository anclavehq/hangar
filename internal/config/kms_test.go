package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateKMS(t *testing.T) {
	certFile := filepath.Join(t.TempDir(), "client.pem")
	if err := os.WriteFile(certFile, []byte("pem"), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}

	tests := []struct {
		name    string
		env     map[string]string
		mutate  func(k *KMSConfig)
		wantErr string
	}{
		{name: "local default", mutate: func(*KMSConfig) {}},
		{name: "unknown backend", mutate: func(k *KMSConfig) { k.Backend = "aws" }, wantErr: "kms.backend"},
		{name: "empty default key", mutate: func(k *KMSConfig) { k.DefaultKey = "" }, wantErr: "kms.default_key"},
		{
			name: "vault token", env: map[string]string{"VAULT_TOKEN": "s.abc"},
			mutate: func(k *KMSConfig) { k.Backend, k.Vault.Endpoint = KMSBackendVault, "https://vault:8200" },
		},
		{
			name:    "vault token env empty",
			env:     map[string]string{"VAULT_TOKEN": ""},
			mutate:  func(k *KMSConfig) { k.Backend, k.Vault.Endpoint = KMSBackendVault, "https://vault:8200" },
			wantErr: "environment variable VAULT_TOKEN is empty",
		},
		{
			name: "vault approle secret missing",
			env:  map[string]string{"VAULT_ROLE_ID": "r", "VAULT_SECRET_ID": ""},
			mutate: func(k *KMSConfig) {
				k.Backend, k.Vault.Endpoint, k.Vault.Auth = KMSBackendVault, "https://vault:8200", VaultAuthAppRole
			},
			wantErr: "VAULT_SECRET_ID",
		},
		{
			name: "vault bad auth",
			mutate: func(k *KMSConfig) {
				k.Backend, k.Vault.Endpoint, k.Vault.Auth = KMSBackendVault, "https://vault:8200", "ldap"
			},
			wantErr: "kms.vault.auth",
		},
		{
			name:    "vault endpoint missing",
			mutate:  func(k *KMSConfig) { k.Backend = KMSBackendVault },
			wantErr: "kms.vault.endpoint",
		},
		{
			name: "kes",
			mutate: func(k *KMSConfig) {
				k.Backend, k.KES = KMSBackendKES, KMSKESConfig{Endpoint: "https://kes:7373", CertFile: certFile, KeyFile: certFile}
			},
		},
		{
			name: "kes plain http",
			mutate: func(k *KMSConfig) {
				k.Backend, k.KES = KMSBackendKES, KMSKESConfig{Endpoint: "http://kes:7373", CertFile: certFile, KeyFile: certFile}
			},
			wantErr: "kms.kes.endpoint",
		},
		{
			name:    "kes without client certificate",
			mutate:  func(k *KMSConfig) { k.Backend, k.KES = KMSBackendKES, KMSKESConfig{Endpoint: "https://kes:7373"} },
			wantErr: "mTLS",
		},
		{
			name: "kes unreadable key file",
			mutate: func(k *KMSConfig) {
				k.Backend, k.KES = KMSBackendKES, KMSKESConfig{Endpoint: "https://kes:7373", CertFile: certFile, KeyFile: certFile + ".missing"}
			},
			wantErr: "kms.kes.key_file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			cfg := DefaultServerConfig()
			tt.mutate(&cfg.KMS)

			err := validateKMS(cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err=%v want containing %q", err, tt.wantErr)
			}
		})
	}
}
