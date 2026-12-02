package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

const (
	migrationLogLine  = "Decoded legacy percent-escaped object keys"
	tokenPurgeLogLine = "Deleted legacy bucket tokens"
	gcAge             = 2 * time.Hour

	snapshotLock       = "lock"
	snapshotEncryption = "encryption"
	snapshotBuckets    = "buckets"
)

type runner struct {
	ctx        context.Context
	report     *harness.Report
	legacyBin  string
	headBin    string
	workDir    string
	configPath string
	logPath    string
	cfg        harness.ServerConfig
	model      *Model
	data       *dataset
}

func main() {
	harness.RunOfflineGCIfRequested()

	legacyBin := flag.String("legacy-bin", "", "path to the v0.15.0 hangar binary")
	headBin := flag.String("head-bin", "", "path to the hangar binary under test")
	workDir := flag.String("work", "", "empty work directory for data, config, logs and manifest")
	apiPort := flag.Int("api-port", 61010, "HTTP API port")
	s3Port := flag.Int("s3-port", 61011, "S3 port")
	flag.Parse()

	if *legacyBin == "" || *headBin == "" || *workDir == "" {
		fmt.Fprintln(os.Stderr, "usage: upgradetest -legacy-bin <v0.15.0 binary> -head-bin <binary> -work <dir>")
		os.Exit(2)
	}

	r, err := newRunner(*legacyBin, *headBin, *workDir, *apiPort, *s3Port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	if err := r.run(); err != nil {
		r.report.Check("upgrade scenario ran to completion", err)
	}

	fmt.Println(r.report.Summary("upgradetest"))
	if r.report.Failed() > 0 {
		os.Exit(1)
	}
}

func newRunner(legacyBin, headBin, workDir string, apiPort, s3Port int) (*runner, error) {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return nil, fmt.Errorf("read work dir: %w", err)
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("work dir %s is not empty", workDir)
	}

	token := make([]byte, 24)
	master := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, fmt.Errorf("generate admin token: %w", err)
	}
	if _, err := rand.Read(master); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}

	r := &runner{
		ctx:        context.Background(),
		report:     harness.NewReport(os.Stdout),
		legacyBin:  legacyBin,
		headBin:    headBin,
		workDir:    workDir,
		configPath: filepath.Join(workDir, "config.toml"),
		logPath:    filepath.Join(workDir, "server.log"),
		model:      newModel(),
		data:       &dataset{},
		cfg: harness.ServerConfig{
			DataDir:      filepath.Join(workDir, "data"),
			APIPort:      apiPort,
			S3Port:       s3Port,
			AdminToken:   hex.EncodeToString(token),
			MasterKeyB64: base64.StdEncoding.EncodeToString(master),
			Compression:  true,
			SyncWrites:   true,
		},
	}
	return r, nil
}

func (r *runner) start(binary, label string, compression bool) (*harness.Server, *Env, error) {
	r.cfg.Compression = compression
	format := harness.ConfigCurrent
	if binary == r.legacyBin {
		format = harness.ConfigV015
	}

	srv, err := harness.StartServer(binary, r.configPath, r.logPath, r.cfg, format, label)
	if err != nil {
		return nil, nil, err
	}

	return srv, r.bindEnv(binary == r.legacyBin), nil
}

func (r *runner) bindEnv(legacy bool) *Env {
	env := newEnv(r.ctx, r.cfg, r.model, legacy)
	r.data.env = env
	return env
}

func (r *runner) stop(srv *harness.Server, label string) error {
	err := srv.Stop()
	r.report.Check(label+" graceful shutdown", err)
	return err
}

func (r *runner) run() error {
	if err := r.seedLegacy(); err != nil {
		return err
	}

	if err := r.firstHeadStart(); err != nil {
		return err
	}
	r.offlineMaintenance("after first HEAD start", false)

	if err := r.headRound("head-2", true, (*dataset).seedHeadRound); err != nil {
		return err
	}
	if err := r.headRound("head-3", false, (*dataset).seedHeadUncompressedRound); err != nil {
		return err
	}
	r.offlineMaintenance("after HEAD writes", true)

	srv, env, err := r.start(r.headBin, "head-4", true)
	if err != nil {
		return err
	}
	r.checkMigrationRanOnce("head-4")
	r.verifyAll(env, "head-4")
	r.checkCleanLog("head-4")
	return r.stop(srv, "head-4")
}

func (r *runner) seedLegacy() error {
	srv, env, err := r.start(r.legacyBin, "legacy-1", true)
	if err != nil {
		return err
	}

	if err := provisionLegacy(r.cfg, r.model); err != nil {
		_ = srv.Stop()
		return fmt.Errorf("provision legacy server: %w", err)
	}
	env = r.bindEnv(true)

	if err := configureLegacyBuckets(env); err != nil {
		_ = srv.Stop()
		return err
	}
	if err := r.data.seedCompressedPhase(); err != nil {
		_ = srv.Stop()
		return fmt.Errorf("seed legacy dataset with compression: %w", err)
	}
	if err := r.stop(srv, "legacy-1"); err != nil {
		return err
	}

	srv, env, err = r.start(r.legacyBin, "legacy-2", false)
	if err != nil {
		return err
	}
	if err := r.data.seedUncompressedPhase(); err != nil {
		_ = srv.Stop()
		return fmt.Errorf("seed legacy dataset without compression: %w", err)
	}

	r.model.Snapshots[snapshotLock] = env.lockSnapshot()
	r.model.Snapshots[snapshotEncryption] = env.encryptionSnapshot()
	r.model.Snapshots[snapshotBuckets] = env.bucketConfigSnapshot()

	r.verifyWith(r.report.Note, env, "legacy baseline")
	r.report.Info("legacy dataset: %s", r.datasetSummary())

	if err := r.saveManifest(); err != nil {
		_ = srv.Stop()
		return err
	}
	return r.stop(srv, "legacy-2")
}

func (r *runner) firstHeadStart() error {
	srv, env, err := r.start(r.headBin, "head-1", true)
	if err != nil {
		return err
	}

	migrated, err := r.sectionCount("head-1", migrationLogLine)
	r.report.Check("head-1 startup log readable", err)
	r.report.Info("head-1 key migration log lines: %d", migrated)

	r.checkTokensPurged("head-1", len(r.model.Tokens))
	r.verifyAll(env, "head-1")
	r.report.Check("head-1 unfinished legacy multipart uploads complete", env.completePendingUploads()...)
	r.report.Check("head-1 completed uploads read back", env.checkCurrentObjects()...)
	r.checkCleanLog("head-1")

	if err := r.saveManifest(); err != nil {
		_ = srv.Stop()
		return err
	}
	return r.stop(srv, "head-1")
}

func (r *runner) headRound(label string, compression bool, seed func(*dataset) error) error {
	srv, env, err := r.start(r.headBin, label, compression)
	if err != nil {
		return err
	}
	r.checkMigrationRanOnce(label)
	r.checkTokensPurged(label, 0)
	r.verifyAll(env, label+" after restart")

	if err := seed(r.data); err != nil {
		_ = srv.Stop()
		return fmt.Errorf("%s writes: %w", label, err)
	}
	mergeSnapshot(r.model.Snapshots[snapshotLock], env.lockSnapshot())
	mergeSnapshot(r.model.Snapshots[snapshotEncryption], env.encryptionSnapshot())

	r.verifyAll(env, label+" after new writes")
	r.checkCleanLog(label)

	if err := r.saveManifest(); err != nil {
		_ = srv.Stop()
		return err
	}
	return r.stop(srv, label)
}

func mergeSnapshot(dst, src map[string]string) {
	for k, v := range src {
		if _, ok := dst[k]; !ok {
			dst[k] = v
		}
	}
}

type checkFunc func(name string, errs ...error)

func (r *runner) verifyAll(env *Env, phase string) {
	r.verifyWith(func(name string, errs ...error) { r.report.Check(name, errs...) }, env, phase)
}

func (r *runner) verifyWith(check checkFunc, env *Env, phase string) {
	check(phase+": objects byte-exact (full + ranges), etag, metadata, tags", env.checkCurrentObjects()...)
	check(phase+": versions and delete markers", env.checkVersions()...)
	check(phase+": LIST v1/v2 with special-char prefixes and delimiter", env.checkLists()...)
	check(phase+": object lock enforced", env.checkObjectLock()...)
	check(phase+": object lock retention and legal hold preserved", compareSnapshot("lock", env.lockSnapshot(), r.model.Snapshots[snapshotLock])...)
	check(phase+": SSE-C objects need the right key", env.checkSSECustomerKeyRequired()...)
	check(phase+": SSE headers preserved", compareSnapshot("encryption", env.encryptionSnapshot(), r.model.Snapshots[snapshotEncryption])...)
	check(phase+": bucket configs preserved", compareSnapshot("bucket", env.bucketConfigSnapshot(), r.model.Snapshots[snapshotBuckets])...)
	check(phase+": S3 keys and permissions", env.checkS3Keys()...)

	if env.legacy {
		check(phase+": HTTP API listing and object_hash", env.checkHTTPListAndObjectHash()...)
		check(phase+": HTTP tokens and permissions", env.checkHTTPTokens()...)
		return
	}
	check(phase+": native data plane and bucket tokens are gone", env.checkNativeAPIGone()...)
	check(phase+": public bucket served anonymously over S3 only", env.checkPublicAnonymousS3()...)
	check(phase+": admin API answers", env.checkAdminAPI()...)
}

func (r *runner) sectionCount(label, needle string) (int, error) {
	section, err := harness.LogSection(r.logPath, label)
	if err != nil {
		return 0, err
	}
	return strings.Count(section, needle), nil
}

func (r *runner) checkTokensPurged(label string, want int) {
	section, err := harness.LogSection(r.logPath, label)
	if err == nil {
		lines := 0
		for _, line := range strings.Split(section, "\n") {
			if !strings.Contains(line, tokenPurgeLogLine) {
				continue
			}
			lines++
			if needle := fmt.Sprintf(`"tokens":%d`, want); !strings.Contains(line, needle) {
				err = errors.Join(err, fmt.Errorf("purge log line %q does not report %d tokens", line, want))
			}
		}
		if wantLines := min(want, 1); lines != wantLines {
			err = errors.Join(err, fmt.Errorf("%d token purge log lines, want %d", lines, wantLines))
		}
	}
	r.report.Check(fmt.Sprintf("%s purged %d legacy bucket tokens", label, want), err)
}

func (r *runner) checkMigrationRanOnce(label string) {
	n, err := r.sectionCount(label, migrationLogLine)
	if err == nil && n != 0 {
		err = fmt.Errorf("key migration ran again (%d log lines)", n)
	}
	r.report.Check(label+" key migration did not run again", err)
}

func (r *runner) checkCleanLog(label string) {
	section, err := harness.LogSection(r.logPath, label)
	if err == nil {
		for _, needle := range []string{"panic:", "fatal error:", "DATA RACE"} {
			if n := strings.Count(section, needle); n > 0 {
				err = errors.Join(err, fmt.Errorf("%d %q lines in server log", n, needle))
			}
		}
	}
	r.report.Check(label+" server log has no panic", err)
}

func (r *runner) offlineMaintenance(label string, expectOrphans bool) {
	rep := r.report

	dry, err := harness.RunGC(r.configPath, true)
	if !rep.Check("gc dry-run "+label, err) {
		return
	}
	rep.Info("gc dry-run %s: chunks=%d orphans=%d inline=%d orphan_inline=%d", label, dry.TotalChunks, dry.OrphanChunks, dry.InlinePayloads, dry.OrphanInline)

	aged, err := harness.AgeChunkFiles(r.cfg.DataDir, gcAge)
	if !rep.Check("age chunk files past the gc grace "+label, err) {
		return
	}

	agedDry, err := harness.RunGC(r.configPath, true)
	if !rep.Check("gc dry-run on aged chunks "+label, err) {
		return
	}

	sweep, err := harness.RunGC(r.configPath, false)
	if err == nil && sweep.DeletedChunks != agedDry.OrphanChunks {
		err = fmt.Errorf("swept %d chunks but the dry-run reported %d orphans", sweep.DeletedChunks, agedDry.OrphanChunks)
	}
	if err == nil && expectOrphans && sweep.DeletedChunks == 0 {
		err = errors.New("no orphan chunk was swept although objects were overwritten and versions deleted")
	}
	rep.Check("gc sweep "+label, err)
	rep.Info("gc sweep %s: aged=%d chunks=%d deleted=%d freed=%d bytes", label, aged, sweep.TotalChunks, sweep.DeletedChunks, sweep.FreedSpace)

	scrub, err := harness.RunScrub(r.headBin, r.configPath)
	if err == nil {
		err = scrub.Clean()
	}
	rep.Check("scrub clean "+label, err)
	rep.Info("scrub %s: chunks=%d bytes=%d", label, scrub.TotalChunks, scrub.BytesScanned)
}

func (r *runner) datasetSummary() string {
	objects, versions, bytes := 0, 0, int64(0)
	for _, b := range r.model.Buckets {
		for _, vs := range b.Keys {
			for _, v := range vs {
				versions++
				if v.Object != nil {
					bytes += v.Object.Spec.Content.Size
				}
			}
		}
		objects += len(b.currentKeys())
	}
	return fmt.Sprintf("%d buckets, %d current objects, %d versions, %d bytes, %d pending uploads, %d tokens, %d s3 keys",
		len(r.model.Buckets), objects, versions, bytes, len(r.model.Pending), len(r.model.Tokens), len(r.model.S3Keys))
}

func (r *runner) saveManifest() error {
	raw, err := json.MarshalIndent(r.model, "", "  ")
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	path := filepath.Join(r.workDir, "manifest.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}
	return nil
}
