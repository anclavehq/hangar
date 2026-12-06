package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMetaShards = 256
	defaultHeartbeat  = 500 * time.Millisecond

	defaultLogRetention = 7 * 24 * time.Hour
	minLogRetention     = time.Second
	minResyncWait       = time.Second

	minScheduleInterval = time.Minute
	minRateLimitWindow  = time.Second
	minHeartbeat        = 10 * time.Millisecond

	minChunkSize = 1024
	maxChunkSize = 64 << 20

	maxErasureShards      = 256
	maxClusterSecrets     = 2
	clusterSecretBytes    = 32
	masterKeyBytes        = 32
	masterKeyEnvVariable  = "HANGAR_MASTER_KEY"
	adminTokenEnvVariable = "HANGAR_ADMIN_TOKEN"
	minAdminTokenLength   = 32

	defaultNotifyConcurrency = 4
	maxNotifyConcurrency     = 256

	defaultReplicationConcurrency = 4
	maxReplicationConcurrency     = 256

	defaultReplicationQueueLimit   = 1_000_000
	defaultReplicationHealInterval = 15 * time.Minute
	minReplicationHealInterval     = time.Minute
	maxReplicationHealInterval     = 24 * time.Hour

	defaultNotifyQueueLimit = 100000

	minDriveSetSize       = 2
	minParityTwoDrives    = 4
	minMetadataCopies     = 2
	defaultMetadataCopies = 3
	defaultParityDivisor  = 4
)

var notifyTargetIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type loadedSecrets struct {
	masterKey       []byte
	adminToken      string
	clusterShared   []byte
	clusterPrevious []byte
}

func validateServerConfig(cfg *serverConfig) (loadedSecrets, error) {
	if err := validateBounds(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if cfg.Cluster.MetaShards == 0 {
		cfg.Cluster.MetaShards = defaultMetaShards
	}
	if cfg.Cluster.Heartbeat == 0 {
		cfg.Cluster.Heartbeat = Duration(defaultHeartbeat)
	}
	if cfg.Cluster.LogRetention == 0 {
		cfg.Cluster.LogRetention = Duration(defaultLogRetention)
	}

	if err := validateIntervals(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateListeners(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateRateLimit(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if _, err := parseTrustedProxies(cfg.API.TrustedProxies); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateTLS(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateNotify(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateSTS(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateKMS(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateReplication(cfg); err != nil {
		return loadedSecrets{}, err
	}

	if err := validateDrives(cfg); err != nil {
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
	if cfg.STS.Enabled && key == nil {
		return loadedSecrets{}, errors.New("sts.enabled requires security.master_key: session secrets are replicated and must be encrypted at rest")
	}
	secrets.masterKey = key

	secrets.adminToken = cfg.API.AdminToken

	if err := validateAdminAccess(cfg, secrets.adminToken); err != nil {
		return loadedSecrets{}, err
	}

	return secrets, nil
}

func validateAdminAccess(cfg *serverConfig, adminToken string) error {
	if adminToken != "" {
		if len(adminToken) < minAdminTokenLength {
			return fmt.Errorf("api.admin_token is %d characters, at least %d are required: generate one with `openssl rand -hex 32`", len(adminToken), minAdminTokenLength)
		}
		return nil
	}

	if cfg.API.AllowUnauthenticatedAdmin && !isLoopbackBind(cfg.API.BindAddr) {
		return fmt.Errorf("api.allow_unauthenticated_admin requires a loopback api.bind_addr such as 127.0.0.1:8080, got %q: set an admin_token to expose the admin API", cfg.API.BindAddr)
	}
	return nil
}

func isLoopbackBind(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type intervalCheck struct {
	field    string
	value    Duration
	min      time.Duration
	disabled bool
}

func validateIntervals(cfg *serverConfig) error {
	checks := []intervalCheck{
		{field: "gc.interval", value: cfg.GC.Interval, min: minScheduleInterval},
		{field: "scrub.interval", value: cfg.Scrub.Interval, min: minScheduleInterval, disabled: cfg.Scrub.Interval == 0},
		{field: "lifecycle.interval", value: cfg.Lifecycle.Interval, min: minScheduleInterval, disabled: !cfg.Lifecycle.Enabled},
		{field: "cluster.heartbeat", value: cfg.Cluster.Heartbeat, min: minHeartbeat},
		{field: "cluster.log_retention", value: cfg.Cluster.LogRetention, min: minLogRetention},
		{field: "cluster.resync_wait", value: cfg.Cluster.ResyncWait, min: minResyncWait, disabled: cfg.Cluster.ResyncWait == 0},
	}

	for _, check := range checks {
		if check.disabled {
			continue
		}
		if time.Duration(check.value) < check.min {
			return fmt.Errorf("%s must be at least %s (got %s)", check.field, check.min, check.value)
		}
	}

	return nil
}

type boundCheck struct {
	field string
	value int64
	min   int64
	max   int64
}

func validateBounds(cfg *serverConfig) error {
	if cfg.DataDirectory == "" {
		return errors.New("data_directory is required")
	}
	if cfg.API.BindAddr == "" {
		return errors.New("api.bind_addr is required")
	}

	checks := []boundCheck{
		{field: "storage.chunk_size", value: int64(cfg.Storage.ChunkSize), min: minChunkSize, max: maxChunkSize},
		{field: "storage.min_free_bytes", value: cfg.Storage.MinFreeBytes, max: math.MaxInt64},
		{field: "storage.min_free_pct", value: int64(cfg.Storage.MinFreePct), max: 100},
		{field: "storage.node_max_bytes", value: cfg.Storage.NodeMaxBytes, max: math.MaxInt64},
		{field: "scrub.rate_bytes_per_sec", value: cfg.Scrub.RateBytesPerSec, max: math.MaxInt64},
		{field: "audit.max_size_mb", value: int64(cfg.Audit.MaxSizeMB), max: math.MaxInt64},
		{field: "audit.max_backups", value: int64(cfg.Audit.MaxBackups), max: math.MaxInt64},
		{field: "audit.retention_days", value: int64(cfg.Audit.RetentionDays), max: math.MaxInt64},
		{field: "cluster.capacity", value: cfg.Cluster.Capacity, max: math.MaxInt64},
		{field: "cluster.ec_data_shards", value: int64(cfg.Cluster.ECDataShards), max: math.MaxInt64},
		{field: "cluster.ec_parity_shards", value: int64(cfg.Cluster.ECParityShards), max: math.MaxInt64},
		{field: "cluster.meta_shards", value: int64(cfg.Cluster.MetaShards), max: math.MaxInt64},
	}

	for _, check := range checks {
		if check.value < check.min || check.value > check.max {
			return fmt.Errorf("%s must be between %d and %d (got %d)", check.field, check.min, check.max, check.value)
		}
	}

	return nil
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

func parseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(entries))

	for _, entry := range entries {
		entry = strings.TrimSpace(entry)

		if prefix, err := netip.ParsePrefix(entry); err == nil {
			prefixes = append(prefixes, prefix.Masked())
			continue
		}

		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("api.trusted_proxies: %q is neither a CIDR nor an IP address", entry)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}

	return prefixes, nil
}

func validateRateLimit(cfg *serverConfig) error {
	if !cfg.RateLimit.Enabled {
		return nil
	}
	if cfg.RateLimit.Max < 1 {
		return fmt.Errorf("rate_limit: max must be >= 1 when enabled (got %d)", cfg.RateLimit.Max)
	}
	if time.Duration(cfg.RateLimit.Window) < minRateLimitWindow {
		return fmt.Errorf("rate_limit: window must be at least %s when enabled (got %s)", minRateLimitWindow, cfg.RateLimit.Window)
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

func validateReplication(cfg *serverConfig) error {
	if cfg.Replication.Concurrency == 0 {
		cfg.Replication.Concurrency = defaultReplicationConcurrency
	}
	if cfg.Replication.Concurrency < 1 || cfg.Replication.Concurrency > maxReplicationConcurrency {
		return fmt.Errorf("replication.concurrency must be between 1 and %d (got %d)", maxReplicationConcurrency, cfg.Replication.Concurrency)
	}

	if cfg.Replication.QueueLimit < 0 {
		return fmt.Errorf("replication.queue_limit must be >= 0 (got %d)", cfg.Replication.QueueLimit)
	}
	if cfg.Replication.QueueLimit == 0 {
		cfg.Replication.QueueLimit = defaultReplicationQueueLimit
	}

	if cfg.Replication.HealInterval == 0 {
		cfg.Replication.HealInterval = Duration(defaultReplicationHealInterval)
	}
	if heal := time.Duration(cfg.Replication.HealInterval); heal < minReplicationHealInterval || heal > maxReplicationHealInterval {
		return fmt.Errorf("replication.heal_interval must be between %s and %s (got %s)", minReplicationHealInterval, maxReplicationHealInterval, cfg.Replication.HealInterval)
	}
	return nil
}

func validateDrives(cfg *serverConfig) error {
	drives := cfg.Storage.Drives
	if len(drives) == 0 {
		if cfg.Storage.Parity != 0 {
			return errors.New("storage.parity needs storage.drives: list the drives of the drive set")
		}
		if cfg.Storage.MetadataCopies != 0 {
			return errors.New("storage.metadata_copies needs storage.drives: list the drives of the drive set")
		}
		return nil
	}

	if cfg.Cluster.Enabled {
		return errors.New("storage.drives cannot be combined with cluster mode: a cluster node keeps its chunks in data_directory")
	}

	dataDir, err := filepath.Abs(cfg.DataDirectory)
	if err != nil {
		return fmt.Errorf("resolve data_directory %q: %w", cfg.DataDirectory, err)
	}

	cleaned := make([]string, len(drives))
	for i, raw := range drives {
		if strings.TrimSpace(raw) == "" {
			return fmt.Errorf("storage.drives[%d] is empty", i)
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			return fmt.Errorf("resolve storage.drives[%d] %q: %w", i, raw, err)
		}
		if abs == dataDir {
			return fmt.Errorf("storage.drives[%d] %q is the data_directory: give each drive its own directory", i, raw)
		}
		if pathWithin(abs, dataDir) || pathWithin(dataDir, abs) {
			return fmt.Errorf("storage.drives[%d] %q is nested with the data_directory %q: keep drives and data_directory side by side", i, raw, cfg.DataDirectory)
		}
		for j, other := range cleaned[:i] {
			if pathWithin(abs, other) || pathWithin(other, abs) {
				return fmt.Errorf("storage.drives[%d] %q overlaps storage.drives[%d] %q: every drive needs its own directory", i, raw, j, drives[j])
			}
		}
		cleaned[i] = abs
	}
	cfg.Storage.Drives = cleaned

	if len(cleaned) < minDriveSetSize {
		if cfg.Storage.Parity != 0 {
			return errors.New("storage.parity needs at least two storage.drives")
		}
		if cfg.Storage.MetadataCopies != 0 {
			return errors.New("storage.metadata_copies needs at least two storage.drives")
		}
		return nil
	}

	n := len(cleaned)
	if cfg.Storage.Parity == 0 {
		cfg.Storage.Parity = defaultParity(n)
	}
	if cfg.Storage.Parity < 1 || cfg.Storage.Parity > n/2 {
		return fmt.Errorf("storage.parity must be between 1 and %d for %d drives (got %d)", max(1, n/2), n, cfg.Storage.Parity)
	}
	if n > maxErasureShards {
		return fmt.Errorf("storage.drives lists %d drives, at most %d are supported", n, maxErasureShards)
	}

	if cfg.Storage.MetadataCopies == 0 {
		cfg.Storage.MetadataCopies = min(defaultMetadataCopies, n)
	}
	if cfg.Storage.MetadataCopies < minMetadataCopies || cfg.Storage.MetadataCopies > n {
		return fmt.Errorf("storage.metadata_copies must be between %d and %d for %d drives (got %d)", minMetadataCopies, n, n, cfg.Storage.MetadataCopies)
	}
	return nil
}

// defaultParity keeps writes going with one drive lost from four drives up: the write quorum is
// one shard more than the data shards.
func defaultParity(drives int) int {
	if drives < minParityTwoDrives {
		return 1
	}
	return max(2, drives/defaultParityDivisor)
}

// driveWarnings flags a parity that leaves no drive to spare for writes.
func driveWarnings(cfg *serverConfig) []string {
	n := len(cfg.Storage.Drives)
	if n < minParityTwoDrives || n-cfg.Storage.Parity+1 < n {
		return nil
	}
	return []string{fmt.Sprintf("storage.parity = %d with %d drives: writes need all %d drives, so one dead drive stops uploads; set parity = 2 to keep writing with a drive down", cfg.Storage.Parity, n, n)}
}

func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validateNotify(cfg *serverConfig) error {
	if cfg.Notify.Concurrency == 0 {
		cfg.Notify.Concurrency = defaultNotifyConcurrency
	}
	if cfg.Notify.Concurrency < 1 || cfg.Notify.Concurrency > maxNotifyConcurrency {
		return fmt.Errorf("notify.concurrency must be between 1 and %d (got %d)", maxNotifyConcurrency, cfg.Notify.Concurrency)
	}

	seen := map[string]bool{}
	for i := range cfg.Notify.Webhooks {
		hook := &cfg.Notify.Webhooks[i]

		if !notifyTargetIDPattern.MatchString(hook.ID) {
			return fmt.Errorf("notify.webhook[%d].id %q must be 1 to 64 letters, digits, '-' or '_'", i, hook.ID)
		}
		if seen[hook.ID] {
			return fmt.Errorf("notify.webhook[%d].id %q is used by another webhook", i, hook.ID)
		}
		seen[hook.ID] = true

		if err := validateWebhookEndpoint(hook.Endpoint); err != nil {
			return fmt.Errorf("notify.webhook[%d].endpoint: %w", i, err)
		}

		if hook.QueueLimit < 0 {
			return fmt.Errorf("notify.webhook[%d].queue_limit must be >= 0 (got %d)", i, hook.QueueLimit)
		}
		if hook.QueueLimit == 0 {
			hook.QueueLimit = defaultNotifyQueueLimit
		}
	}
	return nil
}

func validateWebhookEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q is not a valid URL: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q must use http or https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%q has no host", raw)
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
	if cfg.Cluster.BindAddr == "" {
		return nil, nil, errors.New("cluster: bind_addr required when cluster.enabled=true")
	}
	if err := validateBindAddr("cluster.bind_addr", cfg.Cluster.BindAddr); err != nil {
		return nil, nil, err
	}

	if err := validateErasureCoding(cfg.Cluster.ECDataShards, cfg.Cluster.ECParityShards); err != nil {
		return nil, nil, err
	}
	if cfg.Cluster.TLSBindNodeID && cfg.Cluster.TLSCert == "" {
		return nil, nil, errors.New("cluster: tls_bind_node_id requires tls_cert, tls_key and tls_ca")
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
	raw := cfg.Security.MasterKey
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
