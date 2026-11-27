package gc

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/diskspace"
	"github.com/sowahq/hangar/internal/service/metrics"
	"github.com/sowahq/hangar/internal/storage"
	dbutils "github.com/sowahq/hangar/pkg/database"
)

var (
	lastTickMu sync.RWMutex
	lastTick   time.Time

	clusterLeaderCheck func() bool
)

func SetClusterLeaderCheck(fn func() bool) {
	clusterLeaderCheck = fn
}

func LastTick() time.Time {
	lastTickMu.RLock()
	defer lastTickMu.RUnlock()
	return lastTick
}

func setLastTick(t time.Time) {
	lastTickMu.Lock()
	lastTick = t
	lastTickMu.Unlock()
}

type GCStats struct {
	TotalChunks   int
	OrphanChunks  int
	DeletedChunks int
	FreedSpace    int64

	InlinePayloads int
	OrphanInline   int
	DeletedInline  int
}

const gcGrace = time.Hour

var clusterSweepNotice sync.Once

func RunGarbageCollection(ctx context.Context, dryRun bool) (*GCStats, error) {
	if config.ClusterEnabled() {
		clusterSweepNotice.Do(func() {
			log.Warn().Msg("Garbage collection sweep is disabled in cluster mode: the local metadata view is incomplete")
		})
		return &GCStats{}, nil
	}

	log.Info().Bool("dry_run", dryRun).Msg("Starting garbage collection")

	storage.BeginChunkSweep()
	defer storage.EndChunkSweep()

	if err := storage.EmptyChunkTrash(); err != nil {
		log.Warn().Err(err).Msg("Failed to empty chunk trash")
	}

	live, err := storage.MarkLive(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to mark live chunks")
		return nil, fmt.Errorf("failed to mark live chunks: %w", err)
	}

	now := time.Now()
	inline, err := storage.SweepOrphanInlinePayloads(ctx, live, dryRun, now, gcGrace)
	live.Close()
	if err != nil {
		log.Error().Err(err).Msg("Failed to sweep inline payloads")
		return nil, fmt.Errorf("failed to sweep inline payloads: %w", err)
	}

	stats := &GCStats{
		InlinePayloads: inline.Total,
		OrphanInline:   inline.Orphans,
		DeletedInline:  inline.Deleted,
		FreedSpace:     inline.FreedBytes,
	}

	if err := sweepChunks(ctx, live.Chunks, dryRun, now, stats); err != nil {
		log.Error().Err(err).Msg("Failed to walk chunks directory")
		return nil, fmt.Errorf("failed to walk chunks directory: %w", err)
	}

	log.Info().
		Int("total_chunks", stats.TotalChunks).
		Int("orphan_chunks", stats.OrphanChunks).
		Int("deleted_chunks", stats.DeletedChunks).
		Int("orphan_inline", stats.OrphanInline).
		Int("deleted_inline", stats.DeletedInline).
		Int64("freed_space", stats.FreedSpace).
		Msg("Garbage collection completed")

	metrics.ObserveGC(stats.TotalChunks, stats.OrphanChunks, stats.DeletedChunks, stats.FreedSpace, time.Now())

	return stats, nil
}

func sweepChunks(ctx context.Context, live *storage.LiveChunkSet, dryRun bool, now time.Time, stats *GCStats) error {
	chunksPath := config.ChunksPath()
	log.Debug().Str("chunks_path", chunksPath).Msg("Walking chunks directory")

	cutoff := now.Add(-gcGrace)

	return filepath.WalkDir(chunksPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		if d.IsDir() {
			if path != chunksPath && len(d.Name()) > 0 && d.Name()[0] == '.' {
				return fs.SkipDir
			}
			return nil
		}

		name := d.Name()
		if len(name) > 0 && name[0] == '.' {
			info, statErr := d.Info()
			if statErr != nil || !storage.IsStaleChunkTemp(info.ModTime(), gcGrace, now) {
				return nil
			}
			if !dryRun {
				_ = os.Remove(path)
			}
			return nil
		}

		chunkHash := dbutils.GetChunkHashFromPath(path, chunksPath)
		if chunkHash == "" {
			return nil
		}

		stats.TotalChunks++

		if live.MayContain(chunkHash) {
			return nil
		}

		info, statErr := d.Info()
		if statErr != nil {
			log.Warn().Err(statErr).Str("path", path).Msg("Failed to stat chunk")
			return nil
		}

		if info.ModTime().After(cutoff) {
			log.Debug().Str("chunk", chunkHash).Msg("Skipping young orphan (within grace period)")
			return nil
		}

		if dryRun {
			if storage.IsChunkSweepable(chunkHash) {
				stats.OrphanChunks++
				stats.FreedSpace += info.Size()
			}
			return nil
		}

		removed, rmErr := storage.TrashChunkIfUnpinned(chunkHash, path)
		if removed {
			diskspace.AddUsage(-info.Size())
		}
		if rmErr != nil {
			log.Warn().Err(rmErr).Str("path", path).Msg("Failed to remove chunk")
			return nil
		}
		if !removed {
			log.Debug().Str("chunk", chunkHash).Msg("Skipping chunk used by an in-flight write")
			return nil
		}

		log.Debug().Str("chunk", chunkHash).Str("path", path).Msg("Removed orphan chunk")
		stats.OrphanChunks++
		stats.DeletedChunks++
		stats.FreedSpace += info.Size()
		return nil
	})
}

func sweepNodeLocalTemps(ctx context.Context) {
	if err := storage.EmptyChunkTrash(); err != nil {
		log.Warn().Err(err).Msg("Failed to empty chunk trash")
	}

	removed, err := storage.SweepStaleChunkTemps(ctx, gcGrace, time.Now())
	if err != nil {
		log.Warn().Err(err).Msg("Failed to sweep stale chunk temp files")
		return
	}
	if removed > 0 {
		log.Info().Int("removed", removed).Msg("Removed stale chunk temp files")
	}
}

func StartScheduledGC(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	sweepNodeLocalTemps(ctx)

	interval := time.Duration(config.GCInterval()) * time.Hour
	if interval <= 0 {
		log.Warn().Int("interval_hours", config.GCInterval()).Msg("Scheduled garbage collection disabled: interval must be positive")
		return
	}

	log.Info().Dur("interval", interval).Msg("Starting scheduled garbage collection")

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("Stopping scheduled garbage collection")
			return
		case <-ticker.C:
			runScheduledGC(ctx)
		}
	}
}

func runScheduledGC(ctx context.Context) {
	if config.ClusterEnabled() {
		sweepNodeLocalTemps(ctx)
	}

	if cl := clusterLeaderCheck; cl != nil && !cl() {
		log.Debug().Msg("Skipping garbage collection: not cluster GC leader")
		return
	}

	setLastTick(time.Now())
	log.Info().Msg("Running scheduled garbage collection")

	stats, err := RunGarbageCollection(ctx, false)
	if err != nil {
		log.Error().Err(err).Msg("Scheduled garbage collection failed")
		return
	}
	log.Info().
		Int("deleted_chunks", stats.DeletedChunks).
		Int64("freed_space", stats.FreedSpace).
		Msg("Scheduled garbage collection completed")
}
