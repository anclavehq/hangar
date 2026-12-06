package storage

import (
	"context"
	"os"
	"time"

	"github.com/phuslu/log"
)

type ChunkSweepStats struct {
	Total   int
	Orphans int
	Deleted int
	Freed   int64
}

// SweepChunks moves to the trash every chunk of this node that keep rejects, older than grace and
// neither pinned nor touched by a writer since BeginChunkSweep, and removes stale temp files.
func SweepChunks(ctx context.Context, keep func(id string) bool, dryRun bool, now time.Time, grace time.Duration) (ChunkSweepStats, error) {
	var stats ChunkSweepStats
	backend := ActiveChunkBackend()
	cutoff := now.Add(-grace)

	err := backend.Walk(ctx, func(entry ChunkEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		if entry.TempPath != "" {
			if !dryRun && IsStaleChunkTemp(entry.ModTime, grace, now) {
				_ = os.Remove(entry.TempPath) // a temp already gone was cleaned by its writer
			}
			return nil
		}

		stats.Total++

		if keep(entry.ID) {
			return nil
		}

		if entry.ModTime.After(cutoff) {
			log.Debug().Str("chunk", entry.ID).Msg("Skipping young orphan (within grace period)")
			return nil
		}

		if dryRun {
			if IsChunkSweepable(entry.ID) {
				stats.Orphans++
				stats.Freed += entry.Size
			}
			return nil
		}

		removed, rmErr := backend.TrashIfUnpinned(entry.Key)
		if rmErr != nil {
			log.Warn().Err(rmErr).Str("chunk", entry.ID).Msg("Failed to remove chunk")
			return nil
		}
		if !removed {
			log.Debug().Str("chunk", entry.ID).Msg("Skipping chunk used by an in-flight write")
			return nil
		}

		log.Debug().Str("chunk", entry.ID).Msg("Removed orphan chunk")
		stats.Orphans++
		stats.Deleted++
		stats.Freed += entry.Size
		return nil
	})
	return stats, err
}
