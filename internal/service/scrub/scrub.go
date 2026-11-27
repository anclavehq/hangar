package scrub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/metrics"
	"github.com/sowahq/hangar/internal/storage"
	dbutils "github.com/sowahq/hangar/pkg/database"
)

const (
	quarantineDirName     = ".corrupted"
	checkedRefsGeneration = 1 << 15
)

var chunkFileExists = storage.LocalChunkStore{}.Exists

type Stats struct {
	TotalChunks   int
	BytesScanned  int64
	Corrupted     int
	Quarantined   int
	MissingFiles  int
	DanglingRefs  int
	ShardsSkipped int
	StartedAt     time.Time
	Duration      time.Duration
}

type Opts struct {
	DryRun          bool
	RateBytesPerSec int64
	Context         context.Context
}

var (
	lastTickMu sync.RWMutex
	lastTick   time.Time

	clusterLeaderCheck func() bool
)

func LastTick() time.Time {
	lastTickMu.RLock()
	defer lastTickMu.RUnlock()
	return lastTick
}

func SetClusterLeaderCheck(fn func() bool) {
	clusterLeaderCheck = fn
}

func setLastTick(t time.Time) {
	lastTickMu.Lock()
	lastTick = t
	lastTickMu.Unlock()
}

func Run(opts Opts) (*Stats, error) {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	stats := &Stats{StartedAt: time.Now()}
	chunksPath := config.ChunksPath()
	quarantinePath := filepath.Join(chunksPath, quarantineDirName)

	log.Info().
		Bool("dry_run", opts.DryRun).
		Int64("rate_bytes_per_sec", opts.RateBytesPerSec).
		Str("chunks_path", chunksPath).
		Msg("Starting integrity scrub")

	walkErr := filepath.WalkDir(chunksPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if path != chunksPath && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}

		name := d.Name()
		if strings.HasPrefix(name, ".") {
			return nil
		}

		if isShardFile(name) {
			stats.ShardsSkipped++
			return nil
		}

		if err := storage.WaitForWriteIdle(ctx); err != nil {
			return err
		}

		chunkHash := dbutils.GetChunkHashFromPath(path, chunksPath)
		if !storage.IsValidChunkID(chunkHash) {
			return nil
		}

		if storage.IsChunkPinned(chunkHash) {
			return nil
		}

		stats.TotalChunks++

		info, statErr := d.Info()
		if statErr != nil {
			log.Warn().Err(statErr).Str("path", path).Msg("Stat failed during scrub")
			return nil
		}

		valid, verifyErr := verifyChunkFile(chunkHash, path)
		if verifyErr != nil {
			log.Warn().Err(verifyErr).Str("path", path).Msg("Read failed during scrub")
			return nil
		}

		stats.BytesScanned += info.Size()

		if !valid {
			stats.Corrupted++
			log.Warn().Str("chunk", chunkHash).Str("path", path).Msg("Corrupted chunk detected")
			if !opts.DryRun {
				if quarantineErr := quarantine(path, chunkHash, quarantinePath); quarantineErr != nil {
					log.Error().Err(quarantineErr).Str("chunk", chunkHash).Msg("Quarantine failed")
				} else {
					stats.Quarantined++
				}
			}
		}

		return throttle(ctx, info.Size(), opts.RateBytesPerSec)
	})

	if walkErr != nil {
		stats.Duration = time.Since(stats.StartedAt)
		return stats, fmt.Errorf("walk chunks: %w", walkErr)
	}

	if refErr := checkLiveChunkRefs(ctx, stats); refErr != nil {
		stats.Duration = time.Since(stats.StartedAt)
		return stats, fmt.Errorf("check live chunk refs: %w", refErr)
	}

	stats.Duration = time.Since(stats.StartedAt)

	log.Info().
		Int("total_chunks", stats.TotalChunks).
		Int64("bytes_scanned", stats.BytesScanned).
		Int("corrupted", stats.Corrupted).
		Int("quarantined", stats.Quarantined).
		Int("missing_files", stats.MissingFiles).
		Int("dangling_refs", stats.DanglingRefs).
		Int("shards_skipped", stats.ShardsSkipped).
		Dur("duration", stats.Duration).
		Msg("Integrity scrub completed")

	metrics.ObserveScrub(stats.Corrupted, stats.Quarantined, stats.BytesScanned, stats.MissingFiles, stats.DanglingRefs, time.Now())

	return stats, nil
}

func quarantine(srcPath, hash, quarantineDir string) error {
	if err := os.MkdirAll(quarantineDir, 0755); err != nil {
		return fmt.Errorf("mkdir quarantine: %w", err)
	}

	dst := filepath.Join(quarantineDir, hash)
	if err := os.Rename(srcPath, dst); err != nil {
		return fmt.Errorf("rename to quarantine: %w", err)
	}

	return nil
}

func verifyChunkFile(chunkHash, path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()

	valid, err := storage.VerifyStoredChunkStream(chunkHash, file)
	if !errors.Is(err, storage.ErrChunkNotStreamable) {
		return valid, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return storage.VerifyStoredChunk(chunkHash, data), nil
}

type recentRefs struct {
	current  map[string]struct{}
	previous map[string]struct{}
}

func newRecentRefs() *recentRefs {
	return &recentRefs{current: make(map[string]struct{}), previous: make(map[string]struct{})}
}

func (r *recentRefs) contains(hash string) bool {
	if _, ok := r.current[hash]; ok {
		return true
	}
	_, ok := r.previous[hash]
	return ok
}

func (r *recentRefs) add(hash string) {
	if len(r.current) >= checkedRefsGeneration {
		r.previous, r.current = r.current, make(map[string]struct{}, checkedRefsGeneration)
	}
	r.current[hash] = struct{}{}
}

func checkLiveChunkRefs(ctx context.Context, stats *Stats) error {
	reported := make(map[string]struct{})
	checked := newRecentRefs()
	var waitErr error

	err := storage.ForEachLiveChunkRef(func(hash string) {
		if waitErr != nil {
			return
		}
		if _, done := reported[hash]; done {
			return
		}
		if checked.contains(hash) {
			return
		}

		if !storage.IsValidChunkID(hash) {
			reported[hash] = struct{}{}
			stats.DanglingRefs++
			log.Warn().Str("chunk", hash).Msg("Object metadata references a malformed chunk hash")
			return
		}

		if storage.IsChunkPinned(hash) {
			return
		}

		if waitErr = storage.WaitForWriteIdle(ctx); waitErr != nil {
			return
		}

		exists, err := chunkFileExists(hash)
		if err != nil {
			log.Warn().Err(err).Str("chunk", hash).Msg("Stat failed while checking chunk references")
			return
		}
		if exists {
			checked.add(hash)
			return
		}

		reported[hash] = struct{}{}
		stats.MissingFiles++
		log.Warn().Str("chunk", hash).Msg("Object metadata references a missing chunk file")
	})
	if err != nil {
		return err
	}
	return waitErr
}

func isShardFile(name string) bool {
	i := strings.LastIndex(name, "_s")
	if i <= 0 {
		return false
	}
	suffix := name[i+2:]
	if suffix == "" {
		return false
	}
	for _, c := range suffix {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func throttle(ctx context.Context, bytes, rate int64) error {
	if rate <= 0 || bytes <= 0 {
		return nil
	}

	d := time.Duration(float64(bytes) / float64(rate) * float64(time.Second))
	if d <= 0 {
		return nil
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func StartScheduledScrub(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	hours := config.ScrubIntervalHours()
	if hours <= 0 {
		log.Info().Msg("Scheduled scrub disabled (interval_hours=0)")
		return
	}

	interval := time.Duration(hours) * time.Hour
	log.Info().Dur("interval", interval).Msg("Starting scheduled scrub")

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("Stopping scheduled scrub")
			return
		case <-ticker.C:
			if cl := clusterLeaderCheck; cl != nil && !cl() {
				log.Debug().Msg("Skipping scrub: not cluster GC leader")
				continue
			}
			setLastTick(time.Now())
			log.Info().Msg("Running scheduled scrub")
			stats, err := Run(Opts{
				DryRun:          false,
				RateBytesPerSec: config.ScrubRateBytesPerSec(),
				Context:         ctx,
			})
			if err != nil {
				log.Error().Err(err).Msg("Scheduled scrub failed")
				continue
			}
			log.Info().
				Int("corrupted", stats.Corrupted).
				Int("missing_files", stats.MissingFiles).
				Msg("Scheduled scrub completed")
		}
	}
}
