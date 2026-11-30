package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
)

var ErrNoDriveSet = errors.New("chunks are stored in a single directory: there is no drive set to heal")

const (
	degradedRetryInterval = time.Minute
	fullHealInterval      = 24 * time.Hour
	degradedBatch         = 256
	saturationPoll        = time.Second
)

type HealPhase string

const (
	HealIdle      HealPhase = "idle"
	HealDegraded  HealPhase = "degraded"
	HealFull      HealPhase = "full"
	HealMigrating HealPhase = "migrating"
)

type HealStatus struct {
	Phase              HealPhase  `json:"phase"`
	FullPassRequested  bool       `json:"full_pass_requested"`
	LastFullStarted    *time.Time `json:"last_full_started,omitempty"`
	LastFullFinished   *time.Time `json:"last_full_finished,omitempty"`
	ChunksChecked      int64      `json:"chunks_checked"`
	PiecesRepaired     int64      `json:"pieces_repaired"`
	ChunksMigrated     int64      `json:"chunks_migrated"`
	Failures           int64      `json:"failures"`
	DegradedChunks     int64      `json:"degraded_chunks"`
	LegacyChunksRemain bool       `json:"legacy_chunks_remain"`
}

type HealerConfig struct {
	RateBytesPerSec int64
	Saturated       func() bool
}

// Healer keeps a drive set whole: it rewrites the pieces the degraded list names, walks every
// chunk for missing pieces after a drive is replaced and once a day, and moves chunks left from the
// single-directory layout onto the drives. It yields to foreground writes.
type Healer struct {
	store *LocalECChunkStore
	cfg   HealerConfig

	wake      chan struct{}
	full      atomic.Bool
	lastFull  time.Time
	startedAt time.Time

	mu     sync.Mutex
	status HealStatus
}

func NewHealer(store *LocalECChunkStore, cfg HealerConfig) *Healer {
	h := &Healer{store: store, cfg: cfg, wake: make(chan struct{}, 1), startedAt: time.Now(), status: HealStatus{Phase: HealIdle}}

	store.set.OnReplace(func(int) { h.RequestFull() })
	if len(store.set.ReplacementsPending()) > 0 || store.legacy.Load() {
		h.full.Store(true)
	}
	return h
}

var activeHealer atomic.Pointer[Healer]

func InstallHealer(h *Healer) {
	activeHealer.Store(h)
}

// RequestFullHeal asks the healer for a full pass: offline drives are probed first, so a drive
// that came back is picked up at once.
func RequestFullHeal() (HealStatus, error) {
	h := activeHealer.Load()
	if h == nil {
		return HealStatus{}, ErrNoDriveSet
	}

	h.store.set.Probe()
	h.RequestFull()
	return h.Status(), nil
}

// ReplaceDrive formats the empty directory at path in place of its missing drive; the healer
// then refills it.
func ReplaceDrive(path string) (DriveStatus, error) {
	store, ok := ActiveChunkBackend().(*LocalECChunkStore)
	if !ok {
		return DriveStatus{}, ErrNoDriveSet
	}

	index, err := store.set.Replace(path)
	if err != nil {
		return DriveStatus{}, err
	}
	return store.Drives()[index], nil
}

func CurrentHeal() (HealStatus, error) {
	h := activeHealer.Load()
	if h == nil {
		return HealStatus{}, ErrNoDriveSet
	}
	return h.Status(), nil
}

func (h *Healer) RequestFull() {
	h.full.Store(true)
	h.mu.Lock()
	h.status.FullPassRequested = true
	h.mu.Unlock()

	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *Healer) Status() HealStatus {
	h.mu.Lock()
	defer h.mu.Unlock()

	st := h.status
	st.DegradedChunks = DegradedChunks()
	st.LegacyChunksRemain = h.store.legacy.Load()
	return st
}

func (h *Healer) update(fn func(*HealStatus)) {
	h.mu.Lock()
	fn(&h.status)
	h.mu.Unlock()
}

// Run heals until ctx ends; done is closed on return.
func (h *Healer) Run(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	ticker := time.NewTicker(degradedRetryInterval)
	defer ticker.Stop()

	for {
		if err := h.Pass(ctx); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Heal pass stopped early")
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-h.wake:
		}
	}
}

// Pass runs one round: the degraded list, then a full walk and the migration when they are due.
func (h *Healer) Pass(ctx context.Context) error {
	defer h.update(func(st *HealStatus) { st.Phase = HealIdle })

	if err := h.healDegraded(ctx); err != nil {
		return err
	}

	due := h.lastFull.IsZero() && time.Since(h.startedAt) >= fullHealInterval || !h.lastFull.IsZero() && time.Since(h.lastFull) >= fullHealInterval
	if h.full.Swap(false) || due {
		if err := h.fullPass(ctx); err != nil {
			h.full.Store(true)
			return err
		}
	}

	if h.store.legacy.Load() {
		return h.migrate(ctx)
	}
	return nil
}

func (h *Healer) yield(ctx context.Context, bytes int64) error {
	if h.cfg.Saturated != nil {
		for h.cfg.Saturated() {
			timer := time.NewTimer(saturationPoll)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}

	if err := WaitForWriteIdle(ctx); err != nil {
		return err
	}
	return throttleBytes(ctx, bytes, h.cfg.RateBytesPerSec)
}

func throttleBytes(ctx context.Context, bytes, rate int64) error {
	if rate <= 0 || bytes <= 0 {
		return nil
	}

	timer := time.NewTimer(time.Duration(float64(bytes) / float64(rate) * float64(time.Second)))
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (h *Healer) healDegraded(ctx context.Context) error {
	after := ""
	for {
		entries, err := listDegraded(ctx, after, degradedBatch)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			break
		}
		after = entries[len(entries)-1].id

		h.update(func(st *HealStatus) { st.Phase = HealDegraded })
		for _, entry := range entries {
			if err := h.healEntry(ctx, entry); err != nil {
				return err
			}
		}
	}

	_, err := countDegraded()
	return err
}

func (h *Healer) healEntry(ctx context.Context, entry degradedEntry) error {
	if !h.anyWritable(entry) {
		return nil
	}
	if err := h.yield(ctx, int64(len(entry.missing))*int64(chunkPieceEstimate(h.store))); err != nil {
		return err
	}

	repaired, err := h.store.Repair(ctx, entry.id)
	h.update(func(st *HealStatus) { st.PiecesRepaired += int64(repaired) })

	switch {
	case err == nil, errors.Is(err, ErrChunkNotFound):
		return clearDegraded(entry.id)
	case errors.Is(err, errPiecesPending), errors.Is(err, ErrDrivesUnavailable):
	default:
		h.update(func(st *HealStatus) { st.Failures++ })
		log.Error().Err(err).Str("chunk", entry.id).Msg("Failed to heal degraded chunk")
	}
	return nil
}

// anyWritable reports whether a missing piece of the entry can be written now; while all of them
// belong on offline drives the chunk is not even read.
func (h *Healer) anyWritable(entry degradedEntry) bool {
	order := h.store.placement(entry.id)
	for _, piece := range entry.missing {
		if piece < len(order) && h.store.set.Drive(order[piece]).Writable() {
			return true
		}
	}
	return false
}

func chunkPieceEstimate(s *LocalECChunkStore) int {
	return max(1, replicaThreshold/s.set.Data)
}

// expectedPieces is how many pieces of a chunk the reachable drives should hold.
func (h *Healer) expectedPieces(id string, kind pieceKind) int {
	order := h.store.placement(id)

	n := 0
	for i := 0; i < h.store.pieceCount(kind); i++ {
		if h.store.set.Drive(order[i]).Writable() {
			n++
		}
	}
	return n
}

func (h *Healer) fullPass(ctx context.Context) error {
	pending := h.store.set.ReplacementsPending()
	started := time.Now()
	h.update(func(st *HealStatus) {
		st.Phase = HealFull
		st.FullPassRequested = false
		st.LastFullStarted = &started
	})
	log.Info().Ints("refilling", pending).Msg("Starting a full heal pass over the drive set")

	failures := int64(0)
	err := h.store.Walk(ctx, func(entry ChunkEntry) error {
		if entry.TempPath != "" || entry.legacy {
			return nil
		}
		h.update(func(st *HealStatus) { st.ChunksChecked++ })

		if entry.pieces >= h.expectedPieces(entry.ID, entry.kind) || IsChunkPinned(entry.ID) {
			return nil
		}

		if err := h.yield(ctx, entry.Size); err != nil {
			return err
		}

		repaired, err := h.store.Repair(ctx, entry.ID)
		h.update(func(st *HealStatus) { st.PiecesRepaired += int64(repaired) })

		switch {
		case err == nil, errors.Is(err, ErrChunkNotFound), errors.Is(err, errPiecesPending):
		case errors.Is(err, ErrChunkUnreadable):
			h.update(func(st *HealStatus) { st.Failures++ })
			log.Warn().Err(err).Str("chunk", entry.ID).Msg("Chunk has too few pieces left to heal")
		default:
			failures++
			h.update(func(st *HealStatus) { st.Failures++ })
			log.Error().Err(err).Str("chunk", entry.ID).Msg("Failed to heal chunk")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("full heal pass: %w", err)
	}

	finished := time.Now()
	h.lastFull = finished
	h.update(func(st *HealStatus) { st.LastFullFinished = &finished })

	if failures == 0 {
		for _, index := range pending {
			h.store.set.MarkHealed(index)
		}
	}
	log.Info().Int64("failures", failures).Dur("took", finished.Sub(started)).Msg("Full heal pass finished")
	return nil
}

type StorageLayout string

const (
	LayoutSingleDirectory StorageLayout = "single_directory"
	LayoutDriveSet        StorageLayout = "drive_set"
)

// StorageReport describes where this node keeps its chunks and how healthy that storage is.
type StorageReport struct {
	Layout         StorageLayout `json:"layout"`
	SetID          string        `json:"set_id,omitempty"`
	DataShards     int           `json:"data_shards,omitempty"`
	ParityShards   int           `json:"parity_shards,omitempty"`
	WriteQuorum    int           `json:"write_quorum,omitempty"`
	Drives         []DriveStatus `json:"drives"`
	DegradedChunks int64         `json:"degraded_chunks"`
	Heal           *HealStatus   `json:"heal,omitempty"`
}

func CurrentStorage() StorageReport {
	backend := ActiveChunkBackend()
	report := StorageReport{Layout: LayoutSingleDirectory, Drives: backend.Drives()}

	store, ok := backend.(*LocalECChunkStore)
	if !ok {
		return report
	}

	report.Layout = LayoutDriveSet
	report.SetID = store.set.ID
	report.DataShards = store.set.Data
	report.ParityShards = store.set.Parity
	report.WriteQuorum = store.set.Data + 1
	report.DegradedChunks = DegradedChunks()
	if heal, err := CurrentHeal(); err == nil {
		report.Heal = &heal
	}
	return report
}
