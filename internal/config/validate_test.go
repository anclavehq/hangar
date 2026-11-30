package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
)

func writeConfigFile(t *testing.T, dir, extra string) string {
	t.Helper()

	path := filepath.Join(dir, "config.toml")
	body := fmt.Sprintf("data_directory = %q\n\n[api]\nbind_addr = \":0\"\n%s", dir, extra)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadServerConfigRejectsInvalidValues(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString(make([]byte, 32))
	cluster := fmt.Sprintf("\n[cluster]\nenabled = true\nnode_id = \"n1\"\nbind_addr = \"127.0.0.1:7946\"\nshared_secret_b64 = %q\n", secret)

	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{name: "trusted proxy not an address", extra: "trusted_proxies = [\"10.0.0.0/8\", \"proxy.local\"]\n", wantErr: "api.trusted_proxies"},
		{name: "gc interval zero", extra: "\n[gc]\ninterval = \"0s\"\n", wantErr: "gc.interval"},
		{name: "deprecated gc interval zero", extra: "\n[garbage_collection]\ninterval_hours = 0\n", wantErr: "garbage_collection.interval_hours must be at least 1"},
		{name: "gc interval bare number", extra: "\n[gc]\ninterval = 24\n", wantErr: "not a duration"},
		{name: "chunk size above 64 MiB", extra: "\n[storage]\nchunk_size = 67108865\n", wantErr: "storage.chunk_size"},
		{name: "chunk size below 1 KiB", extra: "\n[storage]\nchunk_size = 1023\n", wantErr: "storage.chunk_size"},
		{name: "min free pct above 100", extra: "\n[storage]\nmin_free_pct = 101\n", wantErr: "storage.min_free_pct"},
		{name: "negative min free bytes", extra: "\n[storage]\nmin_free_bytes = -1\n", wantErr: "storage.min_free_bytes"},
		{name: "negative scrub rate", extra: "\n[scrub]\nrate_bytes_per_sec = -1\n", wantErr: "scrub.rate_bytes_per_sec"},
		{name: "negative audit retention", extra: "\n[audit]\nretention_days = -1\n", wantErr: "audit.retention_days"},
		{name: "negative lifecycle interval", extra: "\n[lifecycle]\ninterval = \"-1h\"\n", wantErr: "lifecycle.interval"},
		{name: "negative heartbeat", extra: cluster + "heartbeat = \"-1ms\"\n", wantErr: "cluster.heartbeat"},
		{name: "negative ec data shards", extra: cluster + "ec_data_shards = -1\nec_parity_shards = -1\n", wantErr: "cluster.ec_data_shards"},
		{name: "rate limit max zero", extra: "\n[rate_limit]\nenabled = true\nmax = 0\nwindow = \"1m\"\n", wantErr: "rate_limit: max"},
		{name: "rate limit window zero", extra: "\n[rate_limit]\nenabled = true\nmax = 10\nwindow = \"0s\"\n", wantErr: "rate_limit: window"},
		{name: "s3 bind without port", extra: "\n[s3]\nenabled = true\nbind_addr = \"localhost\"\n", wantErr: "s3.bind_addr"},
		{name: "metrics bind bad port", extra: "\n[metrics]\nenabled = true\nbind_addr = \"127.0.0.1:99999\"\n", wantErr: "metrics.bind_addr"},
		{name: "ec data without parity", extra: cluster + "ec_data_shards = 4\n", wantErr: "must both be 0 or both be positive"},
		{name: "ec too many shards", extra: cluster + "ec_data_shards = 200\nec_parity_shards = 100\n", wantErr: "must be <= 256"},
		{name: "cluster listen unparsable", extra: fmt.Sprintf("\n[cluster]\nenabled = true\nnode_id = \"n1\"\nlisten = \"nope\"\nshared_secret_b64 = %q\n", secret), wantErr: "cluster.bind_addr"},
		{name: "notify concurrency too high", extra: "\n[notify]\nconcurrency = 1000\n", wantErr: "notify.concurrency"},
		{name: "replication concurrency too high", extra: "\n[replication]\nconcurrency = 1000\n", wantErr: "replication.concurrency"},
		{name: "replication negative queue limit", extra: "\n[replication]\nqueue_limit = -1\n", wantErr: "replication.queue_limit"},
		{name: "replication heal interval too short", extra: "\n[replication]\nheal_interval = \"10s\"\n", wantErr: "replication.heal_interval"},
		{name: "replication heal interval too long", extra: "\n[replication]\nheal_interval = \"48h\"\n", wantErr: "replication.heal_interval"},
		{name: "replication heal interval unparsable", extra: "\n[replication]\nheal_interval = \"soon\"\n", wantErr: "heal_interval"},
		{name: "parity without drives", extra: "\n[storage]\nparity = 1\n", wantErr: "storage.parity needs storage.drives"},
		{name: "parity above half the drives", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/b\", \"/mnt/c\", \"/mnt/d\"]\nparity = 3\n", wantErr: "storage.parity must be between 1 and 2"},
		{name: "negative parity", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/b\"]\nparity = -1\n", wantErr: "storage.parity must be between"},
		{name: "metadata copies without drives", extra: "\n[storage]\nmetadata_copies = 2\n", wantErr: "storage.metadata_copies needs storage.drives"},
		{name: "metadata copies with one drive", extra: "\n[storage]\ndrives = [\"/mnt/a\"]\nmetadata_copies = 2\n", wantErr: "storage.metadata_copies needs at least two"},
		{name: "single metadata copy", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/b\", \"/mnt/c\"]\nmetadata_copies = 1\n", wantErr: "storage.metadata_copies must be between 2 and 3"},
		{name: "more metadata copies than drives", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/b\"]\nmetadata_copies = 3\n", wantErr: "storage.metadata_copies must be between 2 and 2"},
		{name: "duplicate drive", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/b\", \"/mnt/a/\"]\n", wantErr: "overlaps storage.drives[0]"},
		{name: "nested drive", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/a/inner\"]\n", wantErr: "overlaps"},
		{name: "empty drive entry", extra: "\n[storage]\ndrives = [\"/mnt/a\", \" \"]\n", wantErr: "storage.drives[1] is empty"},
		{name: "drives with cluster", extra: "\n[storage]\ndrives = [\"/mnt/a\", \"/mnt/b\"]\n" + cluster, wantErr: "cannot be combined with cluster mode"},
		{name: "webhook without id", extra: "\n[[notify.webhook]]\nendpoint = \"http://hook.local/\"\n", wantErr: "notify.webhook[0].id"},
		{name: "webhook id with spaces", extra: "\n[[notify.webhook]]\nid = \"a b\"\nendpoint = \"http://hook.local/\"\n", wantErr: "notify.webhook[0].id"},
		{name: "webhook duplicate id", extra: "\n[[notify.webhook]]\nid = \"a\"\nendpoint = \"http://hook.local/\"\n\n[[notify.webhook]]\nid = \"a\"\nendpoint = \"http://hook.local/\"\n", wantErr: "used by another webhook"},
		{name: "webhook non http endpoint", extra: "\n[[notify.webhook]]\nid = \"a\"\nendpoint = \"ftp://hook.local/\"\n", wantErr: "must use http or https"},
		{name: "webhook endpoint without host", extra: "\n[[notify.webhook]]\nid = \"a\"\nendpoint = \"http:///path\"\n", wantErr: "has no host"},
		{name: "webhook negative queue limit", extra: "\n[[notify.webhook]]\nid = \"a\"\nendpoint = \"http://hook.local/\"\nqueue_limit = -1\n", wantErr: "queue_limit"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			err := LoadServerConfig(writeConfigFile(t, t.TempDir(), tt.extra))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadServerConfig: err=%v want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadServerConfigAcceptsBoundaryValues(t *testing.T) {
	tests := []struct {
		name  string
		extra string
	}{
		{name: "chunk size at 64 MiB", extra: "\n[storage]\nchunk_size = 67108864\n"},
		{name: "chunk size at 1 KiB", extra: "\n[storage]\nchunk_size = 1024\n"},
		{name: "min free pct at 100", extra: "\n[storage]\nmin_free_pct = 100\n"},
		{name: "rate limit disabled with zeros", extra: "\n[rate_limit]\nenabled = false\nmax = 0\nwindow = \"0s\"\n"},
		{name: "s3 bind any host", extra: "\n[s3]\nenabled = true\nbind_addr = \":9000\"\n"},
		{name: "deprecated lifecycle interval zero with the scheduler on", extra: "\n[lifecycle]\nenabled = true\ninterval_hours = 0\n"},
		{name: "deprecated scrub interval zero", extra: "\n[scrub]\ninterval_hours = 0\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), tt.extra)); err != nil {
				t.Fatalf("LoadServerConfig: %v", err)
			}
		})
	}
}

func TestLoadServerConfigNotifyWebhooks(t *testing.T) {
	tests := []struct {
		name            string
		extra           string
		wantConcurrency int
		wantWebhooks    []NotifyWebhook
	}{
		{name: "no webhook", extra: "", wantConcurrency: defaultNotifyConcurrency},
		{
			name:            "defaults filled",
			extra:           "\n[[notify.webhook]]\nid = \"audit\"\nendpoint = \"https://hook.local/events\"\n",
			wantConcurrency: defaultNotifyConcurrency,
			wantWebhooks:    []NotifyWebhook{{ID: "audit", Endpoint: "https://hook.local/events", QueueLimit: defaultNotifyQueueLimit}},
		},
		{
			name:            "explicit values kept",
			extra:           "\n[notify]\nconcurrency = 8\n\n[[notify.webhook]]\nid = \"a-1\"\nendpoint = \"http://10.0.0.5:8080/\"\nauth_token = \"secret\"\nqueue_limit = 50\n",
			wantConcurrency: 8,
			wantWebhooks:    []NotifyWebhook{{ID: "a-1", Endpoint: "http://10.0.0.5:8080/", AuthToken: "secret", QueueLimit: 50}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), tt.extra)); err != nil {
				t.Fatalf("LoadServerConfig: %v", err)
			}

			if got := NotifyConcurrency(); got != tt.wantConcurrency {
				t.Errorf("NotifyConcurrency=%d want %d", got, tt.wantConcurrency)
			}
			got := NotifyWebhooks()
			if len(got) != len(tt.wantWebhooks) {
				t.Fatalf("NotifyWebhooks=%+v want %+v", got, tt.wantWebhooks)
			}
			for i := range got {
				if got[i] != tt.wantWebhooks[i] {
					t.Errorf("webhook %d = %+v want %+v", i, got[i], tt.wantWebhooks[i])
				}
			}
		})
	}
}

func TestLoadServerConfigReplication(t *testing.T) {
	tests := []struct {
		name             string
		extra            string
		wantQueueLimit   uint64
		wantHealInterval time.Duration
	}{
		{name: "defaults", wantQueueLimit: defaultReplicationQueueLimit, wantHealInterval: defaultReplicationHealInterval},
		{
			name:             "explicit values kept",
			extra:            "\n[replication]\nqueue_limit = 5000\nheal_interval = \"1h30m\"\n",
			wantQueueLimit:   5000,
			wantHealInterval: 90 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), tt.extra)); err != nil {
				t.Fatalf("LoadServerConfig: %v", err)
			}
			if got := ReplicationQueueLimit(); got != tt.wantQueueLimit {
				t.Errorf("ReplicationQueueLimit=%d want %d", got, tt.wantQueueLimit)
			}
			if got := ReplicationHealInterval(); got != tt.wantHealInterval {
				t.Errorf("ReplicationHealInterval=%s want %s", got, tt.wantHealInterval)
			}
		})
	}
}

func TestLoadServerConfigInvalidKeepsPreviousConfig(t *testing.T) {
	tests := []struct {
		name  string
		extra string
	}{
		{name: "validator failure", extra: "\n[storage]\nchunk_size = 10\n"},
		{name: "bad master key", extra: "\n[security]\nmaster_key_b64 = \"!!!\"\n"},
		{name: "tls half configured", extra: "\n[tls]\ncert_file = \"/nonexistent\"\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			goodDir := t.TempDir()
			if err := LoadServerConfig(writeConfigFile(t, goodDir, "\n[storage]\nchunk_size = 2048\n")); err != nil {
				t.Fatalf("LoadServerConfig good: %v", err)
			}
			if err := database.Close(); err != nil {
				t.Fatalf("database.Close: %v", err)
			}

			badDir := t.TempDir()
			if err := LoadServerConfig(writeConfigFile(t, badDir, tt.extra)); err == nil {
				t.Fatalf("LoadServerConfig bad: want error")
			}

			if got := ChunkSize(); got != 2048 {
				t.Errorf("ChunkSize after rejected load = %d, want 2048", got)
			}
			if got := DataPath(); got != goodDir {
				t.Errorf("DataPath after rejected load = %q, want %q", got, goodDir)
			}
			if db := database.LocalStore(); db != nil {
				t.Errorf("rejected config opened the database")
			}
			if _, err := os.Stat(filepath.Join(badDir, "store")); !os.IsNotExist(err) {
				t.Errorf("rejected config created %s/store (stat err=%v)", badDir, err)
			}
		})
	}
}

func TestGettersConcurrentWithFreshConfig(t *testing.T) {
	tests := []struct {
		name    string
		readers int
	}{
		{name: "two readers", readers: 2},
		{name: "many readers", readers: 16},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			start := make(chan struct{})
			var wg sync.WaitGroup
			for range tt.readers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_ = ChunkSize()
					_ = S3Enabled()
					_ = GCInterval()
					_ = ServerConfig()
				}()
			}

			close(start)
			wg.Wait()

			if got := ChunkSize(); got != DefaultServerConfig().Storage.ChunkSize {
				t.Fatalf("ChunkSize = %d, want default", got)
			}
		})
	}
}

func TestStorageDrivesDefaultParity(t *testing.T) {
	tests := []struct {
		name       string
		drives     int
		parity     string
		wantParity int
	}{
		{name: "two drives", drives: 2, wantParity: 1},
		{name: "three drives", drives: 3, wantParity: 1},
		{name: "four drives", drives: 4, wantParity: 2},
		{name: "eight drives", drives: 8, wantParity: 2},
		{name: "twelve drives", drives: 12, wantParity: 3},
		{name: "sixteen drives", drives: 16, wantParity: 4},
		{name: "explicit parity", drives: 6, parity: "parity = 3\n", wantParity: 3},
		{name: "explicit single parity", drives: 4, parity: "parity = 1\n", wantParity: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			dir := t.TempDir()
			drivesRoot := t.TempDir()
			drives := make([]string, tt.drives)
			for i := range drives {
				drives[i] = fmt.Sprintf("%q", filepath.Join(drivesRoot, fmt.Sprintf("d%d", i)))
			}
			extra := fmt.Sprintf("\n[storage]\ndrives = [%s]\n%s", strings.Join(drives, ", "), tt.parity)

			if err := LoadServerConfig(writeConfigFile(t, dir, extra)); err != nil {
				t.Fatalf("LoadServerConfig: %v", err)
			}
			if got := StorageParity(); got != tt.wantParity {
				t.Fatalf("parity = %d, want %d", got, tt.wantParity)
			}
			if got := len(StorageDrives()); got != tt.drives {
				t.Fatalf("drives = %d, want %d", got, tt.drives)
			}
			if got, want := MetadataCopies(), min(3, tt.drives); got != want {
				t.Fatalf("metadata copies = %d, want %d", got, want)
			}
		})
	}
}

func TestStorageDrivesFromEnvironment(t *testing.T) {
	resetConfigForTest(t)

	dir := t.TempDir()
	t.Setenv("HANGAR_STORAGE_DRIVES", filepath.Join(dir, "a")+", "+filepath.Join(dir, "b")+","+filepath.Join(dir, "c"))

	if err := LoadServerConfig(writeConfigFile(t, t.TempDir(), "")); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	want := []string{filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")}
	if got := StorageDrives(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("drives = %v, want %v", got, want)
	}
}

func TestSingleDriveMovesTheChunkRoot(t *testing.T) {
	resetConfigForTest(t)

	dir := t.TempDir()
	drive := filepath.Join(t.TempDir(), "disk")
	if err := LoadServerConfig(writeConfigFile(t, dir, fmt.Sprintf("\n[storage]\ndrives = [%q]\n", drive))); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	if got := ChunksPath(); got != drive+"/chunks" {
		t.Fatalf("ChunksPath = %q, want %q", got, drive+"/chunks")
	}
	if StorageDrives() != nil {
		t.Fatal("a single drive must not form a drive set")
	}
}

func TestStorageParityThatBlocksWritesOnOneLostDriveWarns(t *testing.T) {
	tests := []struct {
		name     string
		drives   int
		parity   int
		wantWarn bool
	}{
		{name: "four drives with parity 1", drives: 4, parity: 1, wantWarn: true},
		{name: "four drives with parity 2", drives: 4, parity: 2},
		{name: "three drives with parity 1", drives: 3, parity: 1},
		{name: "two drives with parity 1", drives: 2, parity: 1},
		{name: "eight drives with parity 1", drives: 8, parity: 1, wantWarn: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			dir := t.TempDir()
			drivesRoot := t.TempDir()
			drives := make([]string, tt.drives)
			for i := range drives {
				drives[i] = fmt.Sprintf("%q", filepath.Join(drivesRoot, fmt.Sprintf("d%d", i)))
			}
			extra := fmt.Sprintf("\n[storage]\ndrives = [%s]\nparity = %d\n", strings.Join(drives, ", "), tt.parity)

			loaded, err := Check(writeConfigFile(t, dir, extra))
			if err != nil {
				t.Fatalf("Check: %v", err)
			}

			warned := false
			for _, w := range loaded.Warnings {
				if strings.Contains(w, "storage.parity") {
					warned = true
				}
			}
			if warned != tt.wantWarn {
				t.Fatalf("warned = %v, want %v (warnings: %v)", warned, tt.wantWarn, loaded.Warnings)
			}
		})
	}
}

func TestLoadServerConfigRejectsDrivesNestedWithTheDataDirectory(t *testing.T) {
	tests := []struct {
		name   string
		drives func(dataDir string) []string
	}{
		{name: "drive inside data_directory", drives: func(dataDir string) []string {
			return []string{filepath.Join(dataDir, "disk-a"), "/mnt/b"}
		}},
		{name: "single drive inside data_directory", drives: func(dataDir string) []string {
			return []string{filepath.Join(dataDir, "disk")}
		}},
		{name: "data_directory inside a drive", drives: func(dataDir string) []string {
			return []string{filepath.Dir(dataDir), "/mnt/b"}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			dir := t.TempDir()
			quoted := make([]string, 0, 2)
			for _, d := range tt.drives(dir) {
				quoted = append(quoted, strconv.Quote(d))
			}
			extra := "\n[storage]\ndrives = [" + strings.Join(quoted, ", ") + "]\n"

			err := LoadServerConfig(writeConfigFile(t, dir, extra))
			if err == nil || !strings.Contains(err.Error(), "nested with the data_directory") {
				t.Fatalf("LoadServerConfig: err=%v, want the nested drive refused", err)
			}
		})
	}
}
