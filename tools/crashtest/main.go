package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

const (
	bucketName = "crash"
	gcAge      = 2 * time.Hour
)

type options struct {
	binary           string
	workDir          string
	cycles           int
	minRun           time.Duration
	maxRun           time.Duration
	writers          int
	keysPerWriter    int
	maintenanceEvery int
	apiPort          int
	s3Port           int
}

type crashRunner struct {
	opts       options
	report     *harness.Report
	cfg        harness.ServerConfig
	configPath string
	logPath    string
	model      *model
	key        harness.S3Key
}

func main() {
	harness.RunOfflineGCIfRequested()

	var opts options
	flag.StringVar(&opts.binary, "bin", "", "path to the hangar binary under test")
	flag.StringVar(&opts.workDir, "work", "", "empty work directory")
	flag.IntVar(&opts.cycles, "cycles", 25, "number of kill -9 cycles")
	flag.DurationVar(&opts.minRun, "min-run", 2*time.Second, "minimum load time before a kill")
	flag.DurationVar(&opts.maxRun, "max-run", 6*time.Second, "maximum load time before a kill")
	flag.IntVar(&opts.writers, "writers", 6, "concurrent writers")
	flag.IntVar(&opts.keysPerWriter, "keys", 20, "keys owned by each writer")
	flag.IntVar(&opts.maintenanceEvery, "maintenance-every", 5, "run offline scrub and gc every N cycles")
	flag.IntVar(&opts.apiPort, "api-port", 61110, "HTTP API port")
	flag.IntVar(&opts.s3Port, "s3-port", 61111, "S3 port")
	flag.Parse()

	if opts.binary == "" || opts.workDir == "" || opts.minRun <= 0 || opts.maxRun < opts.minRun || opts.cycles < 1 {
		fmt.Fprintln(os.Stderr, "usage: crashtest -bin <hangar binary> -work <empty dir> [-cycles N -min-run D -max-run D]")
		os.Exit(2)
	}

	r, err := newCrashRunner(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	started := time.Now()
	if err := r.run(); err != nil {
		r.report.Check("crash scenario ran to completion", err)
	}

	r.report.Info("total runtime %s", time.Since(started).Round(time.Second))
	fmt.Println(r.report.Summary("crashtest"))
	if r.report.Failed() > 0 {
		os.Exit(1)
	}
}

func newCrashRunner(opts options) (*crashRunner, error) {
	if err := os.MkdirAll(opts.workDir, 0o755); err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	entries, err := os.ReadDir(opts.workDir)
	if err != nil {
		return nil, fmt.Errorf("read work dir: %w", err)
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("work dir %s is not empty", opts.workDir)
	}

	token := make([]byte, 24)
	master := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, fmt.Errorf("generate admin token: %w", err)
	}
	if _, err := rand.Read(master); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}

	return &crashRunner{
		opts:       opts,
		report:     harness.NewReport(os.Stdout),
		configPath: filepath.Join(opts.workDir, "config.toml"),
		logPath:    filepath.Join(opts.workDir, "server.log"),
		model:      newModel(),
		cfg: harness.ServerConfig{
			DataDir:      filepath.Join(opts.workDir, "data"),
			APIPort:      opts.apiPort,
			S3Port:       opts.s3Port,
			AdminToken:   hex.EncodeToString(token),
			MasterKeyB64: base64.StdEncoding.EncodeToString(master),
			Compression:  true,
			SyncWrites:   true,
		},
	}, nil
}

func (r *crashRunner) run() error {
	srv, err := harness.StartServer(r.opts.binary, r.configPath, r.logPath, r.cfg, harness.ConfigCurrent, "cycle-0")
	if err != nil {
		return err
	}
	if err := r.provision(); err != nil {
		_ = srv.Kill()
		return err
	}

	rng := mrand.New(mrand.NewPCG(uint64(time.Now().UnixNano()), 1))
	var totalAcked, totalUncertain int64

	for cycle := 1; cycle <= r.opts.cycles; cycle++ {
		acked, uncertain, err := r.loadAndKill(srv, cycle, rng)
		totalAcked += acked
		totalUncertain += uncertain
		if err != nil {
			return err
		}

		if cycle%r.opts.maintenanceEvery == 0 || cycle == r.opts.cycles {
			r.offlineMaintenance(fmt.Sprintf("after cycle %d", cycle))
		}

		label := fmt.Sprintf("cycle-%d", cycle)
		srv, err = harness.StartServer(r.opts.binary, r.configPath, r.logPath, r.cfg, harness.ConfigCurrent, label)
		r.report.Check(label+" restart after kill -9", err)
		if err != nil {
			return err
		}

		cli := r.client()
		r.report.Check(fmt.Sprintf("cycle %d: acknowledged writes durable and reads uncorrupted (%d acked, %d in flight)", cycle, acked, uncertain), r.verify(cli)...)
	}

	r.report.Info("acknowledged operations: %d, in-flight at kill: %d", totalAcked, totalUncertain)
	return srv.Stop()
}

func (r *crashRunner) provision() error {
	admin := harness.NewAdmin(r.cfg.APIURL(), r.cfg.AdminToken)
	if err := admin.CreateBucket(bucketName); err != nil {
		return err
	}

	key, err := admin.CreateS3Key([]string{"read", "write", "delete"}, []string{bucketName})
	if err != nil {
		return err
	}
	r.key = key
	return nil
}

func (r *crashRunner) client() *s3.Client {
	return harness.NewS3Client(r.cfg.S3URL(), r.key, 1)
}

func (r *crashRunner) loadAndKill(srv *harness.Server, cycle int, rng *mrand.Rand) (int64, int64, error) {
	var killed atomic.Bool
	w := &workload{cli: r.client(), bucket: bucketName, model: r.model, keys: r.opts.keysPerWriter, killed: &killed}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		w.run(ctx, r.opts.writers, cycle)
		close(done)
	}()

	span := r.opts.maxRun - r.opts.minRun
	wait := r.opts.minRun
	if span > 0 {
		wait += time.Duration(rng.Int64N(int64(span)))
	}
	time.Sleep(wait)

	killed.Store(true)
	killErr := srv.Kill()
	cancel()
	<-done

	r.report.Check(fmt.Sprintf("cycle %d: no request failed while the server was up", cycle), w.takeErrors()...)
	if killErr != nil {
		return w.acked.Load(), w.pending.Load(), fmt.Errorf("kill -9 in cycle %d: %w", cycle, killErr)
	}
	return w.acked.Load(), w.pending.Load(), nil
}

func (r *crashRunner) verify(cli *s3.Client) []error {
	ctx := context.Background()
	var errs []error
	present := map[string]int64{}

	for _, key := range r.model.sortedKeys() {
		observed, size, err := readOutcome(ctx, cli, key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := r.model.settle(key, observed); err != nil {
			errs = append(errs, err)
			continue
		}
		if observed != absent {
			present[key] = size
		}
	}

	listed, err := listAll(ctx, cli)
	if err != nil {
		return append(errs, err)
	}
	for key, size := range listed {
		want, ok := present[key]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("LIST shows %s but GET says it is absent", key))
		case want != size:
			errs = append(errs, fmt.Errorf("LIST size %d for %s, GET returned %d bytes", size, key, want))
		}
	}
	for key := range present {
		if _, ok := listed[key]; !ok {
			errs = append(errs, fmt.Errorf("GET returns %s but LIST omits it", key))
		}
	}
	return errs
}

func readOutcome(ctx context.Context, cli *s3.Client, key string) (string, int64, error) {
	out, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucketName), Key: aws.String(key)})
	if isNotFound(err) {
		return absent, 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("get %s: %w", key, err)
	}
	defer out.Body.Close()

	body, err := io.ReadAll(out.Body)
	if err != nil {
		return "", 0, fmt.Errorf("read %s: %w", key, err)
	}
	return harness.SHA256Hex(body), int64(len(body)), nil
}

func listAll(ctx context.Context, cli *s3.Client) (map[string]int64, error) {
	listed := map[string]int64{}
	var token *string
	for {
		out, err := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucketName), ContinuationToken: token, MaxKeys: aws.Int32(50)})
		if err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		for _, o := range out.Contents {
			listed[aws.ToString(o.Key)] = aws.ToInt64(o.Size)
		}
		if !aws.ToBool(out.IsTruncated) {
			return listed, nil
		}
		token = out.NextContinuationToken
	}
}

func (r *crashRunner) offlineMaintenance(label string) {
	scrub, err := harness.RunScrub(r.opts.binary, r.configPath)
	if err == nil {
		err = scrub.Clean()
	}
	r.report.Check("scrub clean "+label, err)

	if _, err := harness.AgeChunkFiles(r.cfg.DataDir, gcAge); err != nil {
		r.report.Check("age chunk files "+label, err)
		return
	}

	stats, err := harness.RunGC(r.configPath, false)
	r.report.Check("gc sweep "+label, err)
	r.report.Info("gc %s: chunks=%d deleted=%d inline=%d orphan_inline=%d", label, stats.TotalChunks, stats.DeletedChunks, stats.InlinePayloads, stats.OrphanInline)
}
