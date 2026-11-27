package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/go-playground/validator/v10"
)

const (
	defaultMetaShards  = 256
	defaultHeartbeatMS = 500

	maxErasureShards      = 256
	maxClusterSecrets     = 2
	clusterSecretBytes    = 32
	masterKeyBytes        = 32
	masterKeyEnvVariable  = "HANGAR_MASTER_KEY"
	adminTokenEnvVariable = "HANGAR_ADMIN_TOKEN"
)

type loadedSecrets struct {
	masterKey       []byte
	adminToken      string
	clusterShared   []byte
	clusterPrevious []byte
}

func validateServerConfig(cfg *serverConfig) (loadedSecrets, error) {
	if err := validator.New().Struct(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if cfg.Cluster.MetaShards == 0 {
		cfg.Cluster.MetaShards = defaultMetaShards
	}
	if cfg.Cluster.HeartbeatMS == 0 {
		cfg.Cluster.HeartbeatMS = defaultHeartbeatMS
	}

	if err := validateListeners(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateRateLimit(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateTLS(cfg); err != nil {
		return loadedSecrets{}, err
	}

	var secrets loadedSecrets

	if cfg.Cluster.Enabled {
		shared, previous, err := validateCluster(cfg)
		if err != nil {
			return loadedSecrets{}, err
		}
		secrets.clusterShared = shared
		secrets.clusterPrevious = previous
	}

	key, err := decodeMasterKey(cfg)
	if err != nil {
		return loadedSecrets{}, err
	}
	secrets.masterKey = key

	secrets.adminToken = cfg.API.AdminToken
	if env := os.Getenv(adminTokenEnvVariable); env != "" {
		secrets.adminToken = env
	}

	return secrets, nil
}

func validateListeners(cfg *serverConfig) error {
	if err := validateBindAddr("api.bind_addr", cfg.API.BindAddr); err != nil {
		return err
	}
	if cfg.S3.Enabled {
		if err := validateBindAddr("s3.bind_addr", cfg.S3.BindAddr); err != nil {
			return err
		}
	}
	if cfg.Metrics.Enabled {
		if err := validateBindAddr("metrics.bind_addr", cfg.Metrics.BindAddr); err != nil {
			return err
		}
	}
	return nil
}

func validateBindAddr(field, addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q: %w", field, addr, err)
	}

	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("%s %q: port must be a number between 0 and 65535", field, addr)
	}

	return nil
}

func validateRateLimit(cfg *serverConfig) error {
	if !cfg.RateLimit.Enabled {
		return nil
	}
	if cfg.RateLimit.Max < 1 {
		return fmt.Errorf("rate_limit: max must be >= 1 when enabled (got %d)", cfg.RateLimit.Max)
	}
	if cfg.RateLimit.WindowSec < 1 {
		return fmt.Errorf("rate_limit: window_sec must be >= 1 when enabled (got %d)", cfg.RateLimit.WindowSec)
	}
	return nil
}

func validateTLS(cfg *serverConfig) error {
	if cfg.TLS.CertFile == "" && cfg.TLS.KeyFile == "" {
		return nil
	}
	if cfg.TLS.CertFile == "" || cfg.TLS.KeyFile == "" {
		return errors.New("tls: both cert_file and key_file must be set")
	}
	if _, err := os.Stat(cfg.TLS.CertFile); err != nil {
		return fmt.Errorf("tls: cert_file %q: %w", cfg.TLS.CertFile, err)
	}
	if _, err := os.Stat(cfg.TLS.KeyFile); err != nil {
		return fmt.Errorf("tls: key_file %q: %w", cfg.TLS.KeyFile, err)
	}
	return nil
}

func validateCluster(cfg *serverConfig) ([]byte, []byte, error) {
	if cfg.Cluster.NodeID == "" {
		host, err := os.Hostname()
		if err != nil || host == "" {
			return nil, nil, fmt.Errorf("cluster: node_id required (could not derive from hostname: %v)", err)
		}
		cfg.Cluster.NodeID = host
	}
	if cfg.Cluster.Listen == "" {
		return nil, nil, errors.New("cluster: listen required when cluster.enabled=true")
	}
	if err := validateBindAddr("cluster.listen", cfg.Cluster.Listen); err != nil {
		return nil, nil, err
	}

	if err := validateErasureCoding(cfg.Cluster.ECDataShards, cfg.Cluster.ECParityShards); err != nil {
		return nil, nil, err
	}

	return decodeClusterSecrets(cfg.Cluster.SharedSecretB64)
}

func validateErasureCoding(data, parity int) error {
	if (data == 0) != (parity == 0) {
		return fmt.Errorf("cluster: ec_data_shards (%d) and ec_parity_shards (%d) must both be 0 or both be positive", data, parity)
	}
	if data+parity > maxErasureShards {
		return fmt.Errorf("cluster: ec_data_shards + ec_parity_shards must be <= %d (got %d)", maxErasureShards, data+parity)
	}
	return nil
}

func decodeClusterSecrets(raw string) ([]byte, []byte, error) {
	if raw == "" {
		return nil, nil, errors.New("cluster: shared_secret_b64 required when cluster.enabled=true")
	}

	parts := strings.Split(raw, ",")
	if len(parts) > maxClusterSecrets {
		return nil, nil, fmt.Errorf("cluster: shared_secret_b64 supports at most 2 entries (current,previous), got %d", len(parts))
	}

	decoded := make([][]byte, maxClusterSecrets)
	for i, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			return nil, nil, fmt.Errorf("cluster: shared_secret_b64 entry %d is empty", i)
		}
		secret, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, nil, fmt.Errorf("cluster: shared_secret_b64 entry %d not valid base64: %w", i, err)
		}
		if len(secret) != clusterSecretBytes {
			return nil, nil, fmt.Errorf("cluster: shared_secret_b64 entry %d must decode to 32 bytes (got %d)", i, len(secret))
		}
		decoded[i] = secret
	}

	return decoded[0], decoded[1], nil
}

func decodeMasterKey(cfg *serverConfig) ([]byte, error) {
	raw := cfg.Security.MasterKeyB64
	if env := os.Getenv(masterKeyEnvVariable); env != "" {
		raw = env
	}

	if raw == "" {
		return nil, nil
	}

	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("security: master key is not valid base64: %w", err)
	}
	if len(decoded) != masterKeyBytes {
		return nil, fmt.Errorf("security: master key must decode to 32 bytes (got %d)", len(decoded))
	}

	return decoded, nil
}

func logSecurityPosture(cfg *serverConfig, secrets loadedSecrets) {
	if secrets.masterKey == nil {
		log.Printf("SSE-S3 disabled: no master key configured ([security] master_key_b64 or HANGAR_MASTER_KEY)")
	} else {
		log.Printf("SSE-S3 enabled: master key loaded")
	}

	if secrets.adminToken != "" {
		return
	}

	if cfg.API.AllowUnauthenticatedAdmin {
		log.Printf("admin API is UNAUTHENTICATED — allow_unauthenticated_admin is set; anyone reaching %s controls this node", cfg.API.BindAddr)
		return
	}
	log.Printf("admin API is DISABLED — set [api] admin_token or HANGAR_ADMIN_TOKEN (or allow_unauthenticated_admin to opt in)")
}
