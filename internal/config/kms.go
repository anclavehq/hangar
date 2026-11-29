package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
)

const (
	KMSBackendLocal = "local"
	KMSBackendVault = "vault"
	KMSBackendKES   = "kes"

	VaultAuthToken   = "token"
	VaultAuthAppRole = "approle"

	defaultKMSKey            = "hangar-default"
	defaultVaultMount        = "transit"
	defaultVaultTokenEnv     = "VAULT_TOKEN"
	defaultVaultRoleIDEnv    = "VAULT_ROLE_ID"
	defaultVaultSecretEnv    = "VAULT_SECRET_ID"
	defaultVaultAppRoleMount = "approle"
)

type KMSConfig struct {
	Backend    string         `toml:"backend"`
	DefaultKey string         `toml:"default_key"`
	Vault      KMSVaultConfig `toml:"vault"`
	KES        KMSKESConfig   `toml:"kes"`
}

type KMSVaultConfig struct {
	Endpoint     string `toml:"endpoint"`
	Mount        string `toml:"mount"`
	Namespace    string `toml:"namespace"`
	Auth         string `toml:"auth"`
	TokenEnv     string `toml:"token_env"`
	AppRoleMount string `toml:"approle_mount"`
	RoleIDEnv    string `toml:"role_id_env"`
	SecretIDEnv  string `toml:"secret_id_env"`
	CAFile       string `toml:"ca_file"`
}

type KMSKESConfig struct {
	Endpoint string `toml:"endpoint"`
	CertFile string `toml:"cert_file"`
	KeyFile  string `toml:"key_file"`
	CAFile   string `toml:"ca_file"`
}

func defaultKMSConfig() KMSConfig {
	return KMSConfig{
		Backend:    KMSBackendLocal,
		DefaultKey: defaultKMSKey,
		Vault: KMSVaultConfig{
			Mount:        defaultVaultMount,
			Auth:         VaultAuthToken,
			TokenEnv:     defaultVaultTokenEnv,
			AppRoleMount: defaultVaultAppRoleMount,
			RoleIDEnv:    defaultVaultRoleIDEnv,
			SecretIDEnv:  defaultVaultSecretEnv,
		},
	}
}

func KMS() KMSConfig {
	mu.RLock()
	defer mu.RUnlock()
	return c.KMS
}

func kmsEndpoint(k *KMSConfig) string {
	if k.Backend == KMSBackendKES {
		return k.KES.Endpoint
	}
	return k.Vault.Endpoint
}

func validateKMS(cfg *serverConfig) error {
	k := &cfg.KMS
	if k.DefaultKey == "" {
		return errors.New("kms.default_key must not be empty")
	}

	switch k.Backend {
	case KMSBackendLocal:
		return nil
	case KMSBackendVault:
		return validateVault(&k.Vault)
	case KMSBackendKES:
		return validateKES(&k.KES)
	}
	return fmt.Errorf("kms.backend must be %q, %q or %q (got %q)", KMSBackendLocal, KMSBackendVault, KMSBackendKES, k.Backend)
}

func validateVault(v *KMSVaultConfig) error {
	if err := validateKMSEndpoint("kms.vault.endpoint", v.Endpoint, "http", "https"); err != nil {
		return err
	}
	if v.Mount == "" {
		return errors.New("kms.vault.mount must not be empty")
	}
	if err := validateReadableFile("kms.vault.ca_file", v.CAFile); err != nil {
		return err
	}

	switch v.Auth {
	case VaultAuthToken:
		return requireEnv("kms.vault.token_env", v.TokenEnv)
	case VaultAuthAppRole:
		if err := requireEnv("kms.vault.role_id_env", v.RoleIDEnv); err != nil {
			return err
		}
		return requireEnv("kms.vault.secret_id_env", v.SecretIDEnv)
	}
	return fmt.Errorf("kms.vault.auth must be %q or %q (got %q)", VaultAuthToken, VaultAuthAppRole, v.Auth)
}

func validateKES(k *KMSKESConfig) error {
	if err := validateKMSEndpoint("kms.kes.endpoint", k.Endpoint, "https"); err != nil {
		return err
	}
	if k.CertFile == "" || k.KeyFile == "" {
		return errors.New("kms.kes.cert_file and kms.kes.key_file are required: KES authenticates clients by mTLS certificate")
	}
	for field, path := range map[string]string{"kms.kes.cert_file": k.CertFile, "kms.kes.key_file": k.KeyFile, "kms.kes.ca_file": k.CAFile} {
		if err := validateReadableFile(field, path); err != nil {
			return err
		}
	}
	return nil
}

func validateKMSEndpoint(field, raw string, schemes ...string) error {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Host == "" {
		return fmt.Errorf("%s must be an absolute URL (got %q)", field, raw)
	}
	for _, s := range schemes {
		if u.Scheme == s {
			return nil
		}
	}
	return fmt.Errorf("%s must use %v (got %q)", field, schemes, u.Scheme)
}

func validateReadableFile(field, path string) error {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return f.Close()
}

func requireEnv(field, name string) error {
	if name == "" {
		return fmt.Errorf("%s must name an environment variable", field)
	}
	if os.Getenv(name) == "" {
		return fmt.Errorf("%s: environment variable %s is empty", field, name)
	}
	return nil
}
