package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/memlimit"
	"github.com/anclavehq/hangar/internal/service/object"
)

const (
	chunkSize  = 4 << 20
	bucketName = "stallbench"
	hangGrace  = 30 * time.Second
)

type workload struct {
	name    string
	size    int
	workers int
}

var workloads = []workload{
	{name: "put-1KiB", size: 1 << 10, workers: 16},
	{name: "put-4KiB", size: 4 << 10, workers: 16},
	{name: "put-1MiB", size: 1 << 20, workers: 4},
	{name: "put-64MiB", size: 64 << 20, workers: 2},
}

type recorder struct {
	mu        sync.Mutex
	latencies []time.Duration
	bytes     atomic.Int64
	failures  atomic.Int64
	firstErr  error
}

func (r *recorder) record(d time.Duration, size int) {
	r.mu.Lock()
	r.latencies = append(r.latencies, d)
	r.mu.Unlock()

	r.bytes.Add(int64(size))
}

func (r *recorder) fail(err error) {
	r.failures.Add(1)

	r.mu.Lock()
	if r.firstErr == nil {
		r.firstErr = err
	}
	r.mu.Unlock()
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(int(float64(len(sorted))*p), len(sorted)-1)]
}

func main() {
	duration := flag.Duration("duration", 60*time.Second, "how long to drive the mixed ingest")
	dataDir := flag.String("data", "", "data directory (default: a temporary directory removed on exit)")
	flag.Parse()

	if err := run(*duration, *dataDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(duration time.Duration, dataDir string) error {
	if _, err := memlimit.Apply(memlimit.CgroupRoot); err != nil {
		return fmt.Errorf("apply memory limit: %w", err)
	}

	if dataDir == "" {
		tmp, err := os.MkdirTemp("", "hangar-stallbench-*")
		if err != nil {
			return fmt.Errorf("create data directory: %w", err)
		}
		defer os.RemoveAll(tmp)
		dataDir = tmp
	}

	if err := setupStore(dataDir); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()

	recorders := make([]*recorder, len(workloads))
	var wg sync.WaitGroup
	var seq atomic.Uint64

	start := time.Now()
	for i, w := range workloads {
		recorders[i] = &recorder{}
		for range w.workers {
			wg.Go(func() { drive(ctx, w, recorders[i], &seq) })
		}
	}
	if err := waitWithDeadline(&wg, duration+hangGrace); err != nil {
		return err
	}
	elapsed := time.Since(start)

	report(elapsed, recorders)

	if err := database.Close(); err != nil {
		return fmt.Errorf("close store: %w", err)
	}
	return nil
}

func waitWithDeadline(wg *sync.WaitGroup, deadline time.Duration) error {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-time.After(deadline):
		stalls := database.LocalStore().WriteStallStats()
		return fmt.Errorf("writers still blocked %s after the deadline (completed stalls: %d, total %s)", hangGrace, stalls.Count, stalls.Total)
	}
}

func setupStore(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("create data directory %s: %w", dataDir, err)
	}

	cfgPath := filepath.Join(dataDir, "config.toml")
	contents := fmt.Sprintf(`data_directory = %q

[api]
bind_addr = ":0"

[storage]
chunk_size = %d
enable_compression = true

[garbage_collection]
interval_hours = 24
`, dataDir, chunkSize)

	if err := os.WriteFile(cfgPath, []byte(contents), 0o644); err != nil {
		return fmt.Errorf("write config %s: %w", cfgPath, err)
	}
	if err := config.LoadServerConfig(cfgPath); err != nil {
		return fmt.Errorf("load config %s: %w", cfgPath, err)
	}
	if err := os.MkdirAll(config.ChunksPath(), 0o755); err != nil {
		return fmt.Errorf("create chunks directory: %w", err)
	}
	if err := database.Init(filepath.Join(dataDir, "store"), true); err != nil {
		return fmt.Errorf("open store in %s: %w", dataDir, err)
	}
	return nil
}

func drive(ctx context.Context, w workload, rec *recorder, seq *atomic.Uint64) {
	rng := rand.NewChaCha8([32]byte{byte(seq.Add(1))})
	body := make([]byte, w.size)

	for ctx.Err() == nil {
		n := seq.Add(1)
		rng.Read(body)

		began := time.Now()
		_, err := object.PutObject(&object.PutObjectRequest{
			Bucket:        bucketName,
			Key:           fmt.Sprintf("%s/%d", w.name, n),
			Body:          bytes.NewReader(body),
			ContentLength: int64(len(body)),
			ContentType:   "application/octet-stream",
		})
		if err != nil {
			rec.fail(fmt.Errorf("put %s/%d: %w", w.name, n, err))
			continue
		}
		rec.record(time.Since(began), w.size)
	}
}

func report(elapsed time.Duration, recorders []*recorder) {
	fmt.Printf("elapsed %s, GOMAXPROCS %d, memory limit %d MiB\n\n", elapsed.Round(time.Millisecond), runtime.GOMAXPROCS(0), memoryLimitMiB())
	fmt.Printf("%-10s %8s %10s %10s %10s %10s %8s\n", "workload", "ops", "MiB/s", "p50", "p99", "max", "errors")

	for i, w := range workloads {
		rec := recorders[i]
		sorted := slices.Clone(rec.latencies)
		slices.Sort(sorted)

		var longest time.Duration
		if len(sorted) > 0 {
			longest = sorted[len(sorted)-1]
		}

		fmt.Printf("%-10s %8d %10.1f %10s %10s %10s %8d\n",
			w.name, len(sorted), float64(rec.bytes.Load())/(1<<20)/elapsed.Seconds(),
			percentile(sorted, 0.50).Round(time.Microsecond), percentile(sorted, 0.99).Round(time.Microsecond),
			longest.Round(time.Microsecond), rec.failures.Load())
	}

	for _, rec := range recorders {
		if rec.firstErr != nil {
			fmt.Printf("first error: %v\n", rec.firstErr)
		}
	}

	stalls := database.LocalStore().WriteStallStats()
	fmt.Printf("\nwrite stalls: %d, total %s, longest %s\n", stalls.Count, stalls.Total.Round(time.Millisecond), stalls.Longest.Round(time.Millisecond))
	fmt.Printf("peak rss: %d MiB\n", peakRSSMiB())
}

func memoryLimitMiB() int64 {
	limit := memlimit.Effective()
	if !memlimit.IsLimited(limit) {
		return 0
	}
	return limit >> 20
}

func peakRSSMiB() int64 {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return usage.Maxrss >> 20
	}
	return usage.Maxrss >> 10
}
