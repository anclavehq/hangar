package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/storage/driveset"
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
				return cfg.Cluster.Enabled || storeExists(cfg.DataDirectory)
			},
		},
	}
}

func (l *LoadedConfig) SecretsDir() string {
	return filepath.Join(l.cfg.DataDirectory, secretsDirName)
}

// secretDirs lists where generated secrets are read from: every drive of a drive set, then the
// data directory they are moved from.
func (l *LoadedConfig) secretDirs() []string {
	if !usesDriveSet(l.cfg) {
		return []string{l.SecretsDir()}
	}

	dirs := make([]string, 0, len(l.cfg.Storage.Drives)+1)
	for _, drive := range l.cfg.Storage.Drives {
		dirs = append(dirs, driveSecretsDir(drive))
	}
	return append(dirs, l.SecretsDir())
}

func driveSecretsDir(root string) string {
	return filepath.Join(root, driveset.SystemDirName, secretsDirName)
}

// findSecret returns the first copy of a secret it can read. A directory it cannot look into is
// skipped while another holds the secret, so one failing drive does not stop a start; with no
// copy found, that failure is returned, since generating a new secret could replace a lost one.
func findSecret(dirs []string, fileName string) (string, fs.FileInfo, error) {
	var unreadable []error
	firstUnreadable := ""
	for _, dir := range dirs {
		path := filepath.Join(dir, fileName)
		info, err := os.Stat(path)
		if err == nil {
			if len(unreadable) > 0 {
				log.Warn().Err(errors.Join(unreadable...)).Str("file", fileName).Str("using", path).Msg("Secret unreadable on some drives")
			}
			return path, info, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			if firstUnreadable == "" {
				firstUnreadable = path
			}
			unreadable = append(unreadable, err)
		}
	}
	if len(unreadable) > 0 {
		return firstUnreadable, nil, errors.Join(unreadable...)
	}
	return "", nil, nil
}

func (l *LoadedConfig) useStoredSecrets() error {
	for _, s := range l.bootstrapSecrets() {
		if *s.target != "" {
			continue
		}

		path, info, err := findSecret(l.secretDirs(), s.fileName)
		if err != nil {
			return fmt.Errorf("read %s from %s: %w", s.path, path, err)
		}
		if info == nil {
			continue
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

func (l *LoadedConfig) generateMissingSecrets(set *driveset.Set) ([]GeneratedSecret, error) {
	var generated []GeneratedSecret

	for _, s := range l.bootstrapSecrets() {
		if *s.target != "" || s.skip(l.cfg) {
			continue
		}

		value, err := s.generate()
		if err != nil {
			return generated, fmt.Errorf("generate %s: %w", s.path, err)
		}

		path, err := storeSecret(l.SecretsDir(), set, s.fileName, value)
		if err != nil {
			return generated, fmt.Errorf("store generated %s: %w", s.path, err)
		}

		*s.target = value
		l.sources[s.path] = "generated " + path
		generated = append(generated, GeneratedSecret{Key: s.path, Path: path, Value: value})
	}

	return generated, nil
}

// secretTargets lists where generated secrets are kept: every writable drive of a drive set,
// then the data directory, where the CLI on the server host finds the admin token.
func secretTargets(dataSecrets string, set *driveset.Set) []string {
	if set == nil {
		return []string{dataSecrets}
	}

	var dirs []string
	for _, d := range set.Drives() {
		if d.Writable() {
			dirs = append(dirs, driveSecretsDir(d.Path()))
		}
	}
	return append(dirs, dataSecrets)
}

// storeSecret writes a generated secret to every target and returns the first path written.
func storeSecret(dataSecrets string, set *driveset.Set, fileName, value string) (string, error) {
	first := ""
	var errs []error
	for _, dir := range secretTargets(dataSecrets, set) {
		path := filepath.Join(dir, fileName)
		if err := writeSecretFile(path, value); err != nil {
			errs = append(errs, err)
			continue
		}
		if first == "" {
			first = path
		}
	}
	if first == "" {
		return "", fmt.Errorf("no secrets directory took %s: %w", fileName, errors.Join(errs...))
	}
	if len(errs) > 0 {
		log.Warn().Err(errors.Join(errs...)).Str("file", fileName).Msg("Generated secret not written everywhere")
	}
	return first, nil
}

// mirrorSecrets copies every stored secret to the targets that miss it, so losing a drive or the
// data directory loses no secret.
func mirrorSecrets(dataSecrets string, set *driveset.Set) error {
	dirs := secretTargets(dataSecrets, set)
	for _, fileName := range []string{adminTokenFileName, masterKeyFileName} {
		if err := mirrorSecret(dirs, fileName); err != nil {
			return err
		}
	}
	return nil
}

func mirrorSecret(dirs []string, fileName string) error {
	source, info, err := findSecret(dirs, fileName)
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}
	if info == nil {
		return nil
	}

	content, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}

	for _, dir := range dirs {
		path := filepath.Join(dir, fileName)
		existing, err := os.ReadFile(path)
		if err == nil {
			if !bytes.Equal(bytes.TrimSpace(existing), bytes.TrimSpace(content)) {
				return fmt.Errorf("%s differs from %s: keep the right one in both places", path, source)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warn().Err(err).Str("path", path).Msg("Secret copy unreadable; left as it is")
			continue
		}
		if err := writeSecretFile(path, string(bytes.TrimSpace(content))); err != nil {
			return err
		}
	}
	return nil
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
