package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	secretsDirName     = "secrets"
	adminTokenFileName = "admin-token"
	masterKeyFileName  = "master-key"
	generatedTokenSize = 32

	secretsDirMode  fs.FileMode = 0o700
	secretsFileMode fs.FileMode = 0o600
)

type bootstrapSecret struct {
	path     string
	fileName string
	target   *string
	generate func() (string, error)
	skip     func(cfg *serverConfig) bool
}

type GeneratedSecret struct {
	Key   string
	Path  string
	Value string
}

func (l *LoadedConfig) bootstrapSecrets() []bootstrapSecret {
	return []bootstrapSecret{
		{
			path:     "api.admin_token",
			fileName: adminTokenFileName,
			target:   &l.cfg.API.AdminToken,
			generate: func() (string, error) { return randomSecret(hex.EncodeToString) },
			skip:     func(cfg *serverConfig) bool { return cfg.API.AllowUnauthenticatedAdmin },
		},
		{
			path:     "security.master_key",
			fileName: masterKeyFileName,
			target:   &l.cfg.Security.MasterKey,
			generate: func() (string, error) { return randomSecret(base64.StdEncoding.EncodeToString) },
			skip: func(cfg *serverConfig) bool {
				return cfg.Cluster.Enabled || dirExists(filepath.Join(cfg.DataDirectory, storeDirName))
			},
		},
	}
}

func (l *LoadedConfig) SecretsDir() string {
	return filepath.Join(l.cfg.DataDirectory, secretsDirName)
}

func (l *LoadedConfig) useStoredSecrets() error {
	for _, s := range l.bootstrapSecrets() {
		if *s.target != "" {
			continue
		}

		path := filepath.Join(l.SecretsDir(), s.fileName)
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s from %s: %w", s.path, path, err)
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s from %s: %w", s.path, path, err)
		}

		*s.target = strings.TrimSpace(string(content))
		l.sources[s.path] = "secrets file " + path
		if info.Mode().Perm()&0o077 != 0 {
			l.Warnings = append(l.Warnings, fmt.Sprintf("%s is readable by other users (mode %o): run chmod 600 %s", path, info.Mode().Perm(), path))
		}
	}

	return nil
}

func (l *LoadedConfig) generateMissingSecrets() ([]GeneratedSecret, error) {
	var generated []GeneratedSecret

	for _, s := range l.bootstrapSecrets() {
		if *s.target != "" || s.skip(l.cfg) {
			continue
		}

		value, err := s.generate()
		if err != nil {
			return generated, fmt.Errorf("generate %s: %w", s.path, err)
		}

		path := filepath.Join(l.SecretsDir(), s.fileName)
		if err := writeSecretFile(path, value); err != nil {
			return generated, fmt.Errorf("store generated %s: %w", s.path, err)
		}

		*s.target = value
		l.sources[s.path] = "generated " + path
		generated = append(generated, GeneratedSecret{Key: s.path, Path: path, Value: value})
	}

	return generated, nil
}

func writeSecretFile(path, value string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, secretsDirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, secretsDirMode); err != nil {
		return fmt.Errorf("restrict %s: %w", dir, err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, secretsFileMode)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}

	if _, err := f.WriteString(value + "\n"); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync %s: %w", path, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}

	return nil
}

func randomSecret(encode func([]byte) string) (string, error) {
	buf := make([]byte, generatedTokenSize)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return encode(buf), nil
}
