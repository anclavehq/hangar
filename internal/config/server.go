package config

import (
	"net/netip"
	"slices"
	"sync"
	"time"
)

type serverConfig struct {
	DataDirectory string `toml:"data_directory"`

	Pprof bool `toml:"pprof"`

	API struct {
		BindAddr                  string   `toml:"bind_addr"`
		AdminToken                string   `toml:"admin_token" secret:"true"`
		AllowUnauthenticatedAdmin bool     `toml:"allow_unauthenticated_admin"`
		TrustedProxies            []string `toml:"trusted_proxies"`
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

		SyncWrites bool `toml:"sync_writes"`

		Drives         []string `toml:"drives"`
		Parity         int      `toml:"parity"`
		MetadataCopies int      `toml:"metadata_copies"`
	} `toml:"storage"`

	GC struct {
		Interval Duration `toml:"interval"`
	} `toml:"gc"`

	Scrub struct {
		Interval        Duration `toml:"interval"`
		RateBytesPerSec int64    `toml:"rate_bytes_per_sec"`
	} `toml:"scrub"`

	RateLimit struct {
		Enabled bool     `toml:"enabled"`
		Max     int      `toml:"max"`
		Window  Duration `toml:"window"`
	} `toml:"rate_limit"`

	S3 struct {
		Enabled         bool   `toml:"enabled"`
		BindAddr        string `toml:"bind_addr"`
		Region          string `toml:"region"`
		VirtualHostBase string `toml:"virtual_host_base"`
	} `toml:"s3"`

	Security struct {
		MasterKey string `toml:"master_key" secret:"true"`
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
		Enabled  bool     `toml:"enabled"`
		Interval Duration `toml:"interval"`
	} `toml:"lifecycle"`

	Cluster struct {
		Enabled            bool     `toml:"enabled"`
		NodeID             string   `toml:"node_id"`
		BindAddr           string   `toml:"bind_addr"`
		SharedSecretB64    string   `toml:"shared_secret_b64" secret:"true"`
		Seeds              []string `toml:"seeds"`
		Zone               string   `toml:"zone"`
		Capacity           int64    `toml:"capacity"`
		Tags               []string `toml:"tags"`
		ECDataShards       int      `toml:"ec_data_shards"`
		ECParityShards     int      `toml:"ec_parity_shards"`
		MetaShards         int      `toml:"meta_shards"`
		Heartbeat          Duration `toml:"heartbeat"`
		LogRetention       Duration `toml:"log_retention"`
		ResyncWait         Duration `toml:"resync_wait"`
		MetadataSyncQuorum bool     `toml:"metadata_sync_quorum"`
		TLSCert            string   `toml:"tls_cert"`
		TLSKey             string   `toml:"tls_key"`
		TLSCA              string   `toml:"tls_ca"`
		TLSServerName      string   `toml:"tls_server_name"`
		TLSBindNodeID      bool     `toml:"tls_bind_node_id"`
	} `toml:"cluster"`

	Notify struct {
		Concurrency int             `toml:"concurrency"`
		Webhooks    []NotifyWebhook `toml:"webhook"`
	} `toml:"notify"`

	STS STSConfig `toml:"sts"`

	Replication struct {
		Concurrency  int      `toml:"concurrency"`
		QueueLimit   int64    `toml:"queue_limit"`
		HealInterval Duration `toml:"heal_interval"`
	} `toml:"replication"`
}

type NotifyWebhook struct {
	ID         string `toml:"id"`
	Endpoint   string `toml:"endpoint"`
	AuthToken  string `toml:"auth_token" secret:"true"`
	QueueLimit int64  `toml:"queue_limit"`
}

var masterKey []byte

var adminToken string

var trustedProxies []netip.Prefix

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

	config.Storage.ChunkSize = 4194304
	config.Storage.EnableCompression = true
	config.Storage.SyncWrites = true

	config.GC.Interval = Duration(24 * time.Hour)

	config.RateLimit.Max = 100
	config.RateLimit.Window = Duration(time.Minute)

	config.S3.Enabled = true
	config.S3.BindAddr = ":9000"
	config.S3.Region = "us-east-1"

	config.Metrics.BindAddr = "127.0.0.1:9100"

	config.Audit.MaxSizeMB = 100
	config.Audit.MaxBackups = 5
	config.Audit.RetentionDays = 30

	config.Lifecycle.Enabled = true
	config.Lifecycle.Interval = Duration(24 * time.Hour)

	config.Cluster.MetaShards = defaultMetaShards
	config.Cluster.Heartbeat = Duration(defaultHeartbeat)
	config.Cluster.LogRetention = Duration(defaultLogRetention)

	config.Notify.Concurrency = defaultNotifyConcurrency
	config.Replication.Concurrency = defaultReplicationConcurrency
	config.Replication.QueueLimit = defaultReplicationQueueLimit
	config.Replication.HealInterval = Duration(defaultReplicationHealInterval)

	config.KMS = defaultKMSConfig()

	return config
}

func SyncWrites() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Storage.SyncWrites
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
	return time.Duration(c.Replication.HealInterval)
}

func LifecycleEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Lifecycle.Enabled
}

func LifecycleInterval() time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	return time.Duration(c.Lifecycle.Interval)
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

func RateLimitWindow() time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	return time.Duration(c.RateLimit.Window)
}

func SetRateLimitForTest(enabled bool, max int, window time.Duration) {
	mu.Lock()
	defer mu.Unlock()
	c.RateLimit.Enabled = enabled
	c.RateLimit.Max = max
	c.RateLimit.Window = Duration(window)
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

func TrustedProxies() []netip.Prefix {
	mu.RLock()
	defer mu.RUnlock()
	return trustedProxies
}

func SetTrustedProxiesForTest(prefixes []netip.Prefix) {
	mu.Lock()
	defer mu.Unlock()
	trustedProxies = prefixes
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

	return chunkRootLocked() + "/chunks"
}

func ChunkHashToPath(hash string) string {
	mu.RLock()
	defer mu.RUnlock()

	return chunkRootLocked() + "/chunks/" + hash[:2] + "/" + hash[2:4] + "/" + hash
}

func chunkRootLocked() string {
	if len(c.Storage.Drives) == 1 {
		return c.Storage.Drives[0]
	}
	return c.DataDirectory
}

// SingleStorageDrive is the one drive that holds the chunks when storage.drives lists exactly one.
func SingleStorageDrive() string {
	mu.RLock()
	defer mu.RUnlock()

	if len(c.Storage.Drives) != 1 {
		return ""
	}
	return c.Storage.Drives[0]
}

// StorageDrives lists the drives of an erasure-coded drive set; it is empty unless at least two
// drives are configured.
func StorageDrives() []string {
	mu.RLock()
	defer mu.RUnlock()

	if len(c.Storage.Drives) < minDriveSetSize {
		return nil
	}
	return slices.Clone(c.Storage.Drives)
}

func StorageParity() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Storage.Parity
}

// MetadataCopies is how many drives of a drive set hold a copy of the metadata store.
func MetadataCopies() int {
	mu.RLock()
	defer mu.RUnlock()
	return c.Storage.MetadataCopies
}

func SetStorageDrivesForTest(drives []string, parity int) {
	mu.Lock()
	defer mu.Unlock()

	c.Storage.Drives = slices.Clone(drives)
	c.Storage.Parity = parity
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

func GCInterval() time.Duration {
	mu.RLock()
	defer mu.RUnlock()

	return time.Duration(c.GC.Interval)
}

func ScrubInterval() time.Duration {
	mu.RLock()
	defer mu.RUnlock()

	return time.Duration(c.Scrub.Interval)
}

func ScrubRateBytesPerSec() int64 {
	mu.RLock()
	defer mu.RUnlock()

	return c.Scrub.RateBytesPerSec
}

func SetScrubForTest(interval time.Duration, rateBytesPerSec int64) {
	mu.Lock()
	defer mu.Unlock()

	c.Scrub.Interval = Duration(interval)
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

func ClusterBindAddr() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.BindAddr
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

func ClusterHeartbeat() time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	return time.Duration(c.Cluster.Heartbeat)
}

func ClusterLogRetention() time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	return time.Duration(c.Cluster.LogRetention)
}

func ClusterResyncWait() time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	return time.Duration(c.Cluster.ResyncWait)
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

func ClusterTLSBindNodeID() bool {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.TLSBindNodeID
}

func ClusterTLSServerName() string {
	mu.RLock()
	defer mu.RUnlock()
	return c.Cluster.TLSServerName
}
