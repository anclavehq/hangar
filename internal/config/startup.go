package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/storage/driveset"
)

const storeDirName = "store"

type startMode int

const (
	modeOpen startMode = iota
	modeServer
	modeExisting
)

// StartServer loads the configuration for `hangar server`: it generates the admin token and the
// master key on first start when none is provided, then opens the database.
func StartServer(path string) error {
	return start(path, modeServer)
}

// LoadServerConfig loads the configuration and opens (or creates) the database without
// generating secrets.
func LoadServerConfig(path string) error {
	return start(path, modeOpen)
}

// OpenExisting loads the configuration for an offline command and opens the database, failing
// instead of creating anything when the data directory holds no database.
func OpenExisting(path string) error {
	return start(path, modeExisting)
}

// Check loads and validates the configuration without writing anything.
func Check(path string) (*LoadedConfig, error) {
	loaded, err := Load(path)
	if err != nil {
		return nil, err
	}

	if err := loaded.useStoredSecrets(); err != nil {
		return loaded, err
	}

	if err := checkDataLayout(loaded.cfg.DataDirectory); err != nil {
		return loaded, err
	}

	if _, err := validateServerConfig(loaded.cfg); err != nil {
		return loaded, fmt.Errorf("invalid config: %w", err)
	}
	loaded.Warnings = append(loaded.Warnings, driveWarnings(loaded.cfg)...)

	return loaded, nil
}

func start(path string, mode startMode) error {
	loaded, err := Check(path)
	if err != nil {
		return err
	}

	dataDir := loaded.cfg.DataDirectory
	if mode == modeExisting && !metadataExists(loaded.cfg) {
		return fmt.Errorf("no Hangar database in data_directory %q (%s): check the configuration or start the server once", dataDir, loaded.source("data_directory"))
	}

	var set *driveset.Set
	if usesDriveSet(loaded.cfg) {
		if set, err = openDriveSet(loaded.cfg); err != nil {
			return err
		}
	}
	if set != nil && mode != modeExisting {
		if err := mirrorSecrets(loaded.SecretsDir(), set); err != nil {
			return fmt.Errorf("copy secrets onto the drives: %w", err)
		}
	}

	if mode == modeServer {
		generated, err := loaded.generateMissingSecrets(set)
		if err != nil {
			return err
		}
		announceGenerated(generated)
	}

	secrets, err := validateServerConfig(loaded.cfg)
	if err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	proxies, err := parseTrustedProxies(loaded.cfg.API.TrustedProxies)
	if err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	if err := openDatabase(loaded.cfg, set); err != nil {
		return err
	}
	openedDriveSet.Store(set)
	if set != nil && mode != modeExisting {
		set.OnReplace(func(index int) {
			if err := mirrorSecrets(loaded.SecretsDir(), set); err != nil {
				log.Error().Err(err).Int("drive", index).Msg("Could not copy the secrets to the replacement drive")
			}
		})
	}

	mu.Lock()
	c = loaded.cfg
	masterKey = secrets.masterKey
	adminToken = secrets.adminToken
	trustedProxies = proxies
	clusterSharedSecret = secrets.clusterShared
	clusterPreviousSecret = secrets.clusterPrevious
	mu.Unlock()

	if mode == modeServer {
		loaded.logStartup(secrets)
	}

	return nil
}

func checkDataLayout(dataDir string) error {
	nested := filepath.Join(dataDir, "data")
	if dirExists(filepath.Join(dataDir, storeDirName)) || !dirExists(filepath.Join(nested, storeDirName)) {
		return nil
	}

	return fmt.Errorf("data_directory %q holds no database but %q does: set data_directory = %q (or HANGAR_DATA_DIRECTORY) to keep using it", dataDir, nested, nested)
}

func storeExists(dataDir string) bool {
	return dirExists(filepath.Join(dataDir, storeDirName))
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (l *LoadedConfig) logStartup(secrets loadedSecrets) {
	cfg := l.cfg

	if l.FileFound {
		log.Info().Str("path", l.Path).Msg("Configuration loaded")
	} else {
		log.Info().Str("path", l.Path).Msg("No config file, running with defaults and HANGAR_* environment overrides")
	}
	for _, warning := range l.Warnings {
		log.Warn().Msg(warning)
	}

	log.Info().Str("path", absPath(cfg.DataDirectory)).Msg("Data directory")

	switch {
	case secrets.adminToken != "":
		log.Info().Str("addr", cfg.API.BindAddr).Str("token", l.source("api.admin_token")).Msg("Admin API listening")
	case cfg.API.AllowUnauthenticatedAdmin:
		log.Warn().Str("addr", cfg.API.BindAddr).Msg("Admin API listening WITHOUT authentication (allow_unauthenticated_admin): anyone reaching it controls this node")
	}

	if cfg.S3.Enabled {
		log.Info().Str("addr", cfg.S3.BindAddr).Str("region", cfg.S3.Region).Msg("S3 API listening")
	} else {
		log.Info().Msg("S3 API disabled (s3.enabled = false)")
	}

	if cfg.Metrics.Enabled {
		log.Info().Str("addr", cfg.Metrics.BindAddr).Msg("Metrics listening")
	}

	switch {
	case cfg.KMS.Backend != KMSBackendLocal:
		log.Info().Str("backend", cfg.KMS.Backend).Str("endpoint", kmsEndpoint(&cfg.KMS)).Str("default_key", cfg.KMS.DefaultKey).Msg("KMS backend")
	case secrets.masterKey == nil:
		log.Warn().Msg("No master key: SSE-S3 is disabled and S3 key secrets are stored unencrypted; set [security] master_key or HANGAR_MASTER_KEY")
	default:
		log.Info().Str("master_key", l.source("security.master_key")).Msg("KMS backend local")
	}
}

func announceGenerated(generated []GeneratedSecret) {
	for _, secret := range generated {
		log.Info().Str("key", secret.Key).Str("path", secret.Path).Msg("Generated secret on first start")

		if secret.Key == "api.admin_token" {
			fmt.Printf("\n=== Hangar admin token (shown once, saved to %s) ===\n%s\n=== end of admin token ===\n\n", secret.Path, secret.Value)
		}
	}
}

func absPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

type APIListener struct {
	BindAddr   string
	TLSEnabled bool
}

func ReadAPIListener(path string) (APIListener, error) {
	loaded, err := Load(path)
	if err != nil {
		return APIListener{}, err
	}

	cfg := loaded.cfg
	return APIListener{
		BindAddr:   cfg.API.BindAddr,
		TLSEnabled: cfg.TLS.CertFile != "" && cfg.TLS.KeyFile != "",
	}, nil
}
