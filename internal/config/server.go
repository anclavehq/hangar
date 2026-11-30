package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/sowahq/hangar/internal/database"
)

type serverConfig struct {
	DataDirectory string `toml:"data_directory"`

	Pprof bool `toml:"pprof"`

	API struct {
		BindAddr                  string `toml:"bind_addr"`
		AdminToken                string `toml:"admin_token"`
		AllowUnauthenticatedAdmin bool   `toml:"allow_unauthenticated_admin"`
	} `toml:"api"`

	TLS struct {
		CertFile string `toml:"cert_file"`
		KeyFile  string `toml:"key_file"`
	} `toml:"tls"`

	Storage struct {
		ChunkSize         int  `toml:"chunk_size"`
		EnableCompression bool `toml:"enable_compression"`

		MinFreeBytes int64 `toml:"min_free_bytes"`
		MinFreePct   int   `toml:"min_free_pct"`
		NodeMaxBytes int64 `toml:"node_max_bytes"`

		SyncWrites *bool `toml:"sync_writes"`
	} `toml:"storage"`

	GarbageCollection struct {
		Interval int `toml:"interval_hours"` // Hours between GC runs
	} `toml:"garbage_collection"`

	Scrub struct {
		IntervalHours   int   `toml:"interval_hours"`
		RateBytesPerSec int64 `toml:"rate_bytes_per_sec"`
	} `toml:"scrub"`

	RateLimit struct {
		Enabled   bool `toml:"enabled"`
		Max       int  `toml:"max"`
		WindowSec int  `toml:"window_sec"`
	} `toml:"rate_limit"`

	S3 struct {
		Enabled         bool   `toml:"enabled"`
		BindAddr        string `toml:"bind_addr"`
		Region          string `toml:"region"`
		VirtualHostBase string `toml:"virtual_host_base"`
	} `toml:"s3"`

	Security struct {
		MasterKeyB64 string `toml:"master_key_b64"`
	} `toml:"security"`

	KMS KMSConfig `toml:"kms"`

	Metrics struct {
		Enabled  bool   `toml:"enabled"`
		BindAddr string `toml:"bind_addr"`
	} `toml:"metrics"`

	Audit struct {
		Enabled       bool   `toml:"enabled"`
		Path          string `toml:"path"`
		MaxSizeMB     int    `toml:"max_size_mb"`
		MaxBackups    int    `toml:"max_backups"`
		RetentionDays int    `toml:"retention_days"`
	} `toml:"audit"`

	Lifecycle struct {
		Enabled       bool `toml:"enabled"`
		IntervalHours int  `toml:"interval_hours"`
	} `toml:"lifecycle"`

	Cluster struct {
		Enabled            bool     `toml:"enabled"`
		NodeID             string   `toml:"node_id"`
		Listen             string   `toml:"listen"`
		SharedSecretB64    string   `toml:"shared_secret_b64"`
		Seeds              []string `toml:"seeds"`
		Zone               string   `toml:"zone"`
		Capacity           int64    `toml:"capacity"`
		Tags               []string `toml:"tags"`
		ECDataShards       int      `toml:"ec_data_shards"`
		ECParityShards     int      `toml:"ec_parity_shards"`
		MetaShards         int      `toml:"meta_shards"`
		HeartbeatMS        int      `toml:"heartbeat_ms"`
		MetadataSyncQuorum bool     `toml:"metadata_sync_quorum"`
		TLSCert            string   `toml:"tls_cert"`
		TLSKey             string   `toml:"tls_key"`
		TLSCA              string   `toml:"tls_ca"`
		TLSServerName      string   `toml:"tls_server_name"`
	} `toml:"cluster"`

	Notify struct {
		Concurrency int             `toml:"concurrency"`
		Webhooks    []NotifyWebhook `toml:"webhook"`
	} `toml:"notify"`

	Replication struct {
		Concurrency  int           `toml:"concurrency"`
		QueueLimit   int64         `toml:"queue_limit"`
		HealInterval time.Duration `toml:"heal_interval"`
	} `toml:"replication"`
}

type NotifyWebhook struct {
	ID         string `toml:"id"`
	Endpoint   string `toml:"endpoint"`
	AuthToken  string `toml:"auth_token"`
	QueueLimit int64  `toml:"queue_limit"`
}

var masterKey []byte

var adminToken string

var clusterSharedSecret []byte
var clusterPreviousSecret []byte

var (
	c  = DefaultServerConfig()
	mu sync.RWMutex
)

func DefaultServerConfig() *serverConfig {
	config := new(serverConfig)

	config.DataDirectory = "data"
	config.API.BindAddr = "127.0.0.1:8080"

	// Storage defaults
	config.Storage.ChunkSize = 4194304 // 4MB
	config.Storage.EnableCompression = true

	// GC defaults
	config.GarbageCollection.Interval = 24 // 24 hours

	config.Scrub.IntervalHours = 0
	config.Scrub.RateBytesPerSec = 0

	config.RateLimit.Enabled = false
	config.RateLimit.Max = 100
	config.RateLimit.WindowSec = 60

	config.S3.Enabled = false
	config.S3.BindAddr = ":9000"
	config.S3.Region = "us-east-1"

	config.Metrics.Enabled = false
	config.Metrics.BindAddr = "127.0.0.1:9100"

	config.Audit.Enabled = false
	config.Audit.MaxSizeMB = 100
	config.Audit.MaxBackups = 5
	config.Audit.RetentionDays = 30

	config.Lifecycle.Enabled = false
	config.Lifecycle.IntervalHours = 24

	config.Cluster.Enabled = false
	config.Cluster.ECDataShards = 0
	config.Cluster.ECParityShards = 0
	config.Cluster.MetaShards = 256
	config.Cluster.HeartbeatMS = 500

	config.Notify.Concurrency = defaultNotifyConcurrency
	config.Replication.Concurrency = defaultReplicationConcurrency
	config.Replication.QueueLimit = defaultReplicationQueueLimit
	config.Replication.HealInterval = defaultReplicationHealInterval

	config.KMS = defaultKMSConfig()

	return config
}

func (cfg *serverConfig) clone() *serverConfig {
	copied := *cfg

	if cfg.Storage.SyncWrites != nil {
		syncWrites := *cfg.Storage.SyncWrites
		copied.Storage.SyncWrites = &syncWrites
	}
	copied.Cluster.Seeds = slices.Clone(cfg.Cluster.Seeds)
	copied.Cluster.Tags = slices.Clone(cfg.Cluster.Tags)
	copied.Notify.Webhooks = slices.Clone(cfg.Notify.Webhooks)

	return &copied
}

func SyncWrites() bool {
	mu.RLock()
	defer mu.RUnlock()
	if c.Storage.SyncWrites == nil {
		return true
	}
	return *c.Storage.SyncWrites
}

func NotifyWebhooks() []NotifyWebhook {
	mu.RLock()
	defer mu.RUnlock()
	return slices.Clone(c.Notify.Webhooks)
}

func NotifyConcurrency() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Notify.Concurrency
}

func ReplicationConcurrency() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Replication.Concurrency
}

func ReplicationQueueLimit() uint64 {
	mu.RLock()
	defer mu.RUnlock()
	return uint64(c.Replication.QueueLimit)
}

func ReplicationHealInterval() time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	return c.Replication.HealInterval
}

func LifecycleEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Lifecycle.Enabled
}

func LifecycleIntervalHours() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Lifecycle.IntervalHours
}

func AuditEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()

	return c.Audit.Enabled
}

func AuditPath() string {
	mu.RLock()
	defer mu.RUnlock()

	if c.Audit.Path != "" {
		return c.Audit.Path
	}

	return c.DataDirectory + "/audit.log"
}

func AuditMaxSizeBytes() int64 {
	mu.RLock()
	defer mu.RUnlock()

	return int64(c.Audit.MaxSizeMB) * 1024 * 1024
}

func AuditMaxBackups() int {
	mu.RLock()
	defer mu.RUnlock()

	return c.Audit.MaxBackups
}

func AuditRetentionDays() int {
	mu.RLock()
	defer mu.RUnlock()

	return c.Audit.RetentionDays
}

func SetAuditForTest(enabled bool, path string, maxSizeMB, maxBackups, retentionDays int) {
	mu.Lock()
	defer mu.Unlock()

	c.Audit.Enabled = enabled
	c.Audit.Path = path
	c.Audit.MaxSizeMB = maxSizeMB
	c.Audit.MaxBackups = maxBackups
	c.Audit.RetentionDays = retentionDays
}

func PprofEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Pprof
}

func MetricsEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Metrics.Enabled
}

func MetricsBindAddr() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Metrics.BindAddr
}

func SetMetricsForTest(enabled bool, addr string) {
	mu.Lock()
	defer mu.Unlock()
	c.Metrics.Enabled = enabled
	c.Metrics.BindAddr = addr
}

func S3Enabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.S3.Enabled
}

func S3BindAddr() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.S3.BindAddr
}

func S3Region() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.S3.Region
}

func S3VirtualHostBase() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.S3.VirtualHostBase
}

func RateLimitEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.RateLimit.Enabled
}

func RateLimitMax() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.RateLimit.Max
}

func RateLimitWindowSec() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.RateLimit.WindowSec
}

func SetRateLimitForTest(enabled bool, max, windowSec int) {
	mu.Lock()
	defer mu.Unlock()
	c.RateLimit.Enabled = enabled
	c.RateLimit.Max = max
	c.RateLimit.WindowSec = windowSec
}

func LoadServerConfig(path string) error {
	mu.Lock()
	defer mu.Unlock()

	loaded := c.clone()

	if _, err := toml.DecodeFile(path, loaded); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("load config %q: %w", path, err)
		}

		if writeErr := writeDefaultConfig(path, loaded); writeErr != nil {
			return writeErr
		}
	}

	secrets, err := validateServerConfig(loaded)
	if err != nil {
		return fmt.Errorf("invalid config %q: %w", path, err)
	}

	syncWrites := true
	if loaded.Storage.SyncWrites != nil {
		syncWrites = *loaded.Storage.SyncWrites
	}

	if err := database.Init(loaded.DataDirectory, syncWrites); err != nil {
		return err
	}

	c = loaded
	masterKey = secrets.masterKey
	adminToken = secrets.adminToken
	clusterSharedSecret = secrets.clusterShared
	clusterPreviousSecret = secrets.clusterPrevious

	logSecurityPosture(loaded, secrets)

	return nil
}

func writeDefaultConfig(path string, defaults *serverConfig) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create default config %q: %w", path, err)
	}
	defer f.Close()

	if err := toml.NewEncoder(f).Encode(defaults); err != nil {
		return fmt.Errorf("write default config %q: %w", path, err)
	}

	return nil
}

func AdminToken() string {
	mu.RLock()
	defer mu.RUnlock()
	return adminToken
}

func AllowUnauthenticatedAdmin() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.API.AllowUnauthenticatedAdmin
}

func SetAllowUnauthenticatedAdminForTest(allow bool) {
	mu.Lock()
	defer mu.Unlock()
	c.API.AllowUnauthenticatedAdmin = allow
}

func SetAdminTokenForTest(tok string) {
	mu.Lock()
	defer mu.Unlock()
	adminToken = tok
}

func TLSEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.TLS.CertFile != "" && c.TLS.KeyFile != ""
}

func TLSCertFile() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.TLS.CertFile
}

func TLSKeyFile() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.TLS.KeyFile
}

func MasterKey() []byte {
	mu.RLock()
	defer mu.RUnlock()
	return masterKey
}

func SetMasterKeyForTest(k []byte) {
	mu.Lock()
	defer mu.Unlock()
	masterKey = k
}

func ChunksPath() string {
	mu.RLock()
	defer mu.RUnlock()

	return c.DataDirectory + "/chunks"
}

func ChunkHashToPath(hash string) string {
	mu.RLock()
	defer mu.RUnlock()

	return c.DataDirectory + "/chunks/" + hash[:2] + "/" + hash[2:4] + "/" + hash
}

func ServerConfig() *serverConfig {
	mu.RLock()
	defer mu.RUnlock()

	return c
}

func ChunkSize() int {
	mu.RLock()
	defer mu.RUnlock()

	return c.Storage.ChunkSize
}

func MinFreeBytes() int64 {
	mu.RLock()
	defer mu.RUnlock()

	return c.Storage.MinFreeBytes
}

func MinFreePct() int {
	mu.RLock()
	defer mu.RUnlock()

	return c.Storage.MinFreePct
}

func NodeMaxBytes() int64 {
	mu.RLock()
	defer mu.RUnlock()

	return c.Storage.NodeMaxBytes
}

func SetDiskSafeguardForTest(minFreeBytes int64, minFreePct int, nodeMaxBytes int64) {
	mu.Lock()
	defer mu.Unlock()

	c.Storage.MinFreeBytes = minFreeBytes
	c.Storage.MinFreePct = minFreePct
	c.Storage.NodeMaxBytes = nodeMaxBytes
}

func CompressionEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()

	return c.Storage.EnableCompression
}

func SetCompressionForTest(enabled bool) {
	mu.Lock()
	defer mu.Unlock()

	c.Storage.EnableCompression = enabled
}

func GCInterval() int {
	mu.RLock()
	defer mu.RUnlock()

	return c.GarbageCollection.Interval
}

func ScrubIntervalHours() int {
	mu.RLock()
	defer mu.RUnlock()

	return c.Scrub.IntervalHours
}

func ScrubRateBytesPerSec() int64 {
	mu.RLock()
	defer mu.RUnlock()

	return c.Scrub.RateBytesPerSec
}

func SetScrubForTest(intervalHours int, rateBytesPerSec int64) {
	mu.Lock()
	defer mu.Unlock()

	c.Scrub.IntervalHours = intervalHours
	c.Scrub.RateBytesPerSec = rateBytesPerSec
}

func DataPath() string {
	mu.RLock()
	defer mu.RUnlock()

	return c.DataDirectory
}

func ClusterEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.Enabled
}

func ClusterNodeID() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.NodeID
}

func ClusterListen() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.Listen
}

func ClusterSeeds() []string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.Seeds
}

func ClusterZone() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.Zone
}

func ClusterCapacity() int64 {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.Capacity
}

func ClusterTags() []string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.Tags
}

func ClusterPreviousSharedSecret() []byte {
	mu.RLock()
	defer mu.RUnlock()
	return clusterPreviousSecret
}

func ClusterSharedSecret() []byte {
	mu.RLock()
	defer mu.RUnlock()
	return clusterSharedSecret
}

func ECDataShards() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.ECDataShards
}

func ECParityShards() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.ECParityShards
}

func MetaShards() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.MetaShards
}

func HeartbeatMS() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.HeartbeatMS
}

func MetadataSyncQuorum() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.MetadataSyncQuorum
}

func ClusterTLSCert() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.TLSCert
}

func ClusterTLSKey() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.TLSKey
}

func ClusterTLSCA() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.TLSCA
}

func ClusterTLSServerName() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.TLSServerName
}

type APIListener struct {
	BindAddr   string
	TLSEnabled bool
}

func ReadAPIListener(path string) (APIListener, error) {
	cfg := DefaultServerConfig()

	if _, err := toml.DecodeFile(path, cfg); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return APIListener{}, fmt.Errorf("load config %q: %w", path, err)
	}

	return APIListener{
		BindAddr:   cfg.API.BindAddr,
		TLSEnabled: cfg.TLS.CertFile != "" && cfg.TLS.KeyFile != "",
	}, nil
}
