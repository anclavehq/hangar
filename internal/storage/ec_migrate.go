package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/phuslu/log"

	"github.com/sowahq/hangar/internal/service/diskspace"
)

// migrate moves chunks of the single-directory layout onto the drive set. A whole chunk is
// deleted only after every one of its pieces is durable on its drive.
func (h *Healer) migrate(ctx context.Context) error {
	if h.store.set.WritableCount() < h.store.set.Total() {
		return nil
	}

	h.update(func(st *HealStatus) { st.Phase = HealMigrating })

	remaining := false
	err := walkLegacyChunks(ctx, h.store.legacyRoot, func(entry ChunkEntry) error {
		if err := h.yield(ctx, entry.Size); err != nil {
			return err
		}

		moved, err := h.store.migrateChunk(entry.ID)
		if err != nil {
			remaining = true
			h.update(func(st *HealStatus) { st.Failures++ })
			log.Error().Err(err).Str("chunk", entry.ID).Msg("Failed to move chunk onto the drive set")
			return nil
		}
		if !moved {
			remaining = true
			return nil
		}
		h.update(func(st *HealStatus) { st.ChunksMigrated++ })
		return nil
	})
	if err != nil {
		return fmt.Errorf("move chunks onto the drive set: %w", err)
	}

	if !remaining && !hasChunkFiles(h.store.legacyRoot) {
		h.store.legacy.Store(false)
		log.Info().Str("path", h.store.legacyRoot).Msg("Every chunk of the single-directory layout now lives on the drive set")
	}
	return nil
}

func (s *LocalECChunkStore) migrateChunk(id string) (bool, error) {
	PinChunk(id)
	defer unpinChunk(id)

	release := claimChunk(id)
	defer release()

	path := s.legacyPath(id)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("open %s: %w", path, err)
	}
	payload, err := io.ReadAll(f)
	_ = f.Close() // read-only handle: the data is already in memory
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}

	if !VerifyStoredChunk(id, payload) {
		return false, fmt.Errorf("chunk %s does not match its id: left in place for scrub", id)
	}

	kind := kindForPayload(len(payload))
	order := s.placement(id)
	present := s.presentPieces(id, order, kind)

	sink := newECChunkSink(s)
	if err := sink.write(id, kind, payload, slices.Clone(present), func() {}); err != nil {
		return false, err
	}
	if err := sink.flush(); err != nil {
		return false, errors.Join(err, s.removeNewPieces(id, order, kind, present))
	}
	if countTrue(s.presentPieces(id, order, kind)) < s.pieceCount(kind) {
		return false, nil
	}

	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("remove migrated chunk %s: %w", path, err)
	}
	diskspace.AddUsage(-int64(len(payload)))
	return true, nil
}

// removeNewPieces deletes the pieces a failed migration wrote: below the write quorum they only
// shadow the intact single-directory file.
func (s *LocalECChunkStore) removeNewPieces(id string, order []int, kind pieceKind, before []bool) error {
	var errs []error
	for i, had := range before {
		if had {
			continue
		}
		path := s.piecePath(order[i], id, kind, i)
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove partial piece %s: %w", path, err))
			continue
		}
		diskspace.AddUsage(-info.Size())
	}
	return errors.Join(errs...)
}
