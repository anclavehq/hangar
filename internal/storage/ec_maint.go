package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage/driveset"
	"github.com/anclavehq/hangar/internal/storage/ec"
	"github.com/anclavehq/hangar/pkg/sysinfo"
)

var (
	errPiecesPending = errors.New("pieces wait for an offline drive")

	ErrChunkUndecided = errors.New("pieces of the chunk are on offline drives: its health is known once they return")
)

func (s *LocalECChunkStore) chunksRoot(drive int) string {
	return filepath.Join(s.set.Drive(drive).Path(), chunksDirName)
}

func (s *LocalECChunkStore) reachableDrives() []int {
	var out []int
	for _, d := range s.set.Drives() {
		if d.Writable() {
			out = append(out, d.Index)
		}
	}
	return out
}

func parsePieceName(name string) (string, pieceKind, bool) {
	for _, kind := range []pieceKind{pieceShard, pieceReplica} {
		i := strings.LastIndex(name, kind.suffix())
		if i <= 0 {
			continue
		}
		digits := name[i+len(kind.suffix()):]
		if digits == "" || strings.Trim(digits, "0123456789") != "" {
			continue
		}
		if id := name[:i]; IsValidChunkID(id) {
			return id, kind, true
		}
	}
	return "", 0, false
}

func (s *LocalECChunkStore) unionDirNames(drives []int, rel string) []string {
	seen := map[string]struct{}{}
	for _, drive := range drives {
		entries, err := os.ReadDir(filepath.Join(s.chunksRoot(drive), rel))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				s.set.Drive(drive).ReportError(err)
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				seen[e.Name()] = struct{}{}
			}
		}
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Walk reports every chunk once, however many drives hold a piece of it: the drives are read
// together one hash-prefix directory at a time, so memory stays bounded by one directory.
func (s *LocalECChunkStore) Walk(ctx context.Context, fn func(ChunkEntry) error) error {
	drives := s.reachableDrives()

	for _, top := range s.unionDirNames(drives, "") {
		for _, mid := range s.unionDirNames(drives, top) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.walkLeaf(drives, filepath.Join(top, mid), fn); err != nil {
				return err
			}
		}
	}

	if !s.legacy.Load() {
		return nil
	}
	return walkLegacyChunks(ctx, s.legacyRoot, fn)
}

func (s *LocalECChunkStore) walkLeaf(drives []int, rel string, fn func(ChunkEntry) error) error {
	chunks := map[string]*ChunkEntry{}

	for _, drive := range drives {
		dir := filepath.Join(s.chunksRoot(drive), rel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				s.set.Drive(drive).ReportError(err)
			}
			continue
		}

		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}

			if strings.HasPrefix(e.Name(), ".") {
				if err := fn(ChunkEntry{TempPath: filepath.Join(dir, e.Name()), Size: info.Size(), ModTime: info.ModTime()}); err != nil {
					return err
				}
				continue
			}

			id, kind, ok := parsePieceName(e.Name())
			if !ok {
				continue
			}
			entry := chunks[id]
			if entry == nil {
				entry = &ChunkEntry{ID: id, Key: id, kind: kind}
				chunks[id] = entry
			}
			if kind == entry.kind {
				entry.pieces++
			}
			entry.Size += info.Size()
			if info.ModTime().After(entry.ModTime) {
				entry.ModTime = info.ModTime()
			}
		}
	}

	ids := make([]string, 0, len(chunks))
	for id := range chunks {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	for _, id := range ids {
		if err := fn(*chunks[id]); err != nil {
			return err
		}
	}
	return nil
}

func walkLegacyChunks(ctx context.Context, root string, fn func(ChunkEntry) error) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || !IsValidChunkID(d.Name()) {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return nil
		}
		return fn(ChunkEntry{ID: d.Name(), Key: d.Name(), Size: info.Size(), ModTime: info.ModTime(), legacy: true})
	})
}

func (s *LocalECChunkStore) readAll(id string) (*pieceSet, error) {
	order := s.placement(id)

	shards := s.newPieceSet(pieceShard)
	s.readPieces(id, order, shards, indexRange(0, s.set.Total()))
	if shards.found() {
		return shards, nil
	}

	replicas := s.newPieceSet(pieceReplica)
	s.readPieces(id, order, replicas, indexRange(0, s.pieceCount(pieceReplica)))
	if replicas.found() {
		return replicas, nil
	}

	unreachable := len(shards.indexesWith(pieceUnreachable, false)) + len(replicas.indexesWith(pieceUnreachable, false))
	shards.release()
	replicas.release()
	if unreachable > 0 {
		return nil, fmt.Errorf("chunk %s: %w: none of its pieces is on a reachable drive", id, errPiecesPending)
	}
	return nil, ErrChunkNotFound
}

func (s *LocalECChunkStore) needed(kind pieceKind) int {
	if kind == pieceReplica {
		return 1
	}
	return s.set.Data
}

func joinParts(parts [][]byte, size int64) []byte {
	out := make([]byte, 0, size)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func (s *LocalECChunkStore) Verify(_ context.Context, id string) (ChunkHealth, error) {
	if err := validateECChunkID(id); err != nil {
		return ChunkHealth{}, err
	}

	set, err := s.readAll(id)
	if (errors.Is(err, ErrChunkNotFound) || errors.Is(err, errPiecesPending)) && s.legacy.Load() {
		if legacy, legacyErr := verifyChunkFile(id, s.legacyPath(id)); legacyErr == nil || errors.Is(err, ErrChunkNotFound) {
			return legacy, legacyErr
		}
	}
	if errors.Is(err, errPiecesPending) {
		return ChunkHealth{}, fmt.Errorf("%w: %w", ErrChunkUndecided, err)
	}
	if err != nil {
		return ChunkHealth{}, err
	}
	defer set.release()

	health := ChunkHealth{Missing: set.indexesWith(pieceAbsent, false), Corrupt: set.indexesWith(pieceCorrupt, false)}
	for i, st := range set.status {
		if st == pieceValid {
			health.Bytes += int64(ec.HeaderLen + len(set.pieces[i].body))
		}
	}

	intact := false
	if set.valid() >= s.needed(set.kind) {
		parts, size, err := s.dataSlices(set)
		intact = err == nil && VerifyStoredChunk(id, joinParts(parts, size))
	}

	if !intact && s.legacy.Load() {
		if legacy, err := verifyChunkFile(id, s.legacyPath(id)); err == nil && !legacy.Damaged {
			return legacy, nil
		}
	}

	unreachable := len(set.indexesWith(pieceUnreachable, false))
	if !intact && unreachable > 0 && set.valid()+unreachable >= s.needed(set.kind) {
		return ChunkHealth{}, fmt.Errorf("chunk %s: %w: %d valid, %d unreachable", id, ErrChunkUndecided, set.valid(), unreachable)
	}

	health.Damaged = len(health.Missing) > 0 || len(health.Corrupt) > 0 || !intact
	health.Recoverable = intact
	return health, nil
}

func verifyChunkFile(id, path string) (ChunkHealth, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ChunkHealth{}, fmt.Errorf("read chunk %s: %w", id, err)
	}
	return ChunkHealth{Bytes: int64(len(data)), Damaged: !VerifyStoredChunk(id, data)}, nil
}

// rebuild returns the body of every piece of a chunk, recomputing lost shards from the valid
// ones, after checking the rebuilt payload against the chunk id.
func (s *LocalECChunkStore) rebuild(id string, set *pieceSet) ([][]byte, int64, error) {
	if set.valid() < s.needed(set.kind) {
		return nil, 0, fmt.Errorf("chunk %s: %w: %d valid pieces, %d needed", id, ErrChunkUnreadable, set.valid(), s.needed(set.kind))
	}

	parts, size, err := s.dataSlices(set)
	if err != nil {
		return nil, 0, fmt.Errorf("chunk %s: %w", id, err)
	}
	payload := joinParts(parts, size)
	if !VerifyStoredChunk(id, payload) {
		return nil, 0, fmt.Errorf("chunk %s: %w: rebuilt payload does not match its id", id, ErrChunkUnreadable)
	}

	if set.kind == pieceReplica {
		bodies := make([][]byte, s.pieceCount(pieceReplica))
		for i := range bodies {
			bodies[i] = payload
		}
		return bodies, size, nil
	}

	shards := make([][]byte, s.set.Total())
	for i, st := range set.status {
		if st == pieceValid {
			shards[i] = bytes.Clone(set.pieces[i].body)
		}
	}
	if err := s.enc.Reconstruct(shards); err != nil {
		return nil, 0, fmt.Errorf("chunk %s: %w: %v", id, ErrChunkUnreadable, err)
	}
	return shards, size, nil
}

// Repair rewrites the missing and damaged pieces of a chunk on their drives. It returns how
// many pieces it wrote, and errPiecesPending when some belong on a drive that is offline.
func (s *LocalECChunkStore) Repair(_ context.Context, id string) (int, error) {
	if err := validateECChunkID(id); err != nil {
		return 0, err
	}

	PinChunk(id)
	defer unpinChunk(id)

	set, err := s.readAll(id)
	if err != nil {
		return 0, err
	}
	defer set.release()

	unreachable := set.indexesWith(pieceUnreachable, false)
	broken := append(set.indexesWith(pieceAbsent, false), set.indexesWith(pieceCorrupt, false)...)
	if len(broken) == 0 {
		if len(unreachable) > 0 {
			return 0, errPiecesPending
		}
		return 0, nil
	}

	bodies, size, err := s.rebuild(id, set)
	if err != nil {
		return 0, err
	}

	chunk := &placedChunk{id: id, kind: set.kind, order: s.placement(id), durable: make([]bool, len(set.status))}
	for i, st := range set.status {
		chunk.durable[i] = st == pieceValid || st == pieceUnreachable
	}

	dirs := make([]dirSyncSet, s.set.Total())
	for i := range dirs {
		dirs[i] = dirSyncSet{}
	}
	s.writePieces(id, chunk, bodies, size, func(drive int, dir string) { dirs[drive].add(dir) })
	failed := s.syncDriveDirs(dirs)

	written := 0
	for _, i := range broken {
		if chunk.durable[i] && !failed[chunk.order[i]] {
			written++
		}
	}

	if written < len(broken) {
		return written, fmt.Errorf("chunk %s: %w: %d of %d pieces rewritten", id, ErrDrivesUnavailable, written, len(broken))
	}
	if len(unreachable) > 0 {
		return written, errPiecesPending
	}
	return written, nil
}

func (s *LocalECChunkStore) Quarantine(id string) error {
	if err := validateECChunkID(id); err != nil {
		return err
	}

	var errs []error
	for _, f := range s.existingFiles(id) {
		errs = append(errs, quarantineFile(f.path, filepath.Join(s.chunksRoot(f.drive), quarantineDirName)))
	}
	if s.legacy.Load() {
		if _, err := os.Lstat(s.legacyPath(id)); err == nil && !s.legacyVerifies(id) {
			errs = append(errs, quarantineFile(s.legacyPath(id), filepath.Join(s.legacyRoot, quarantineDirName)))
		}
	}
	return errors.Join(errs...)
}

func (s *LocalECChunkStore) legacyVerifies(id string) bool {
	health, err := verifyChunkFile(id, s.legacyPath(id))
	return err == nil && !health.Damaged
}

func (s *LocalECChunkStore) TrashIfUnpinned(id string) (bool, error) {
	if err := validateECChunkID(id); err != nil {
		return false, err
	}

	files := s.existingFiles(id)
	if s.legacy.Load() {
		if info, err := os.Lstat(s.legacyPath(id)); err == nil {
			files = append(files, pieceFile{drive: -1, path: s.legacyPath(id), size: info.Size()})
		}
	}
	if len(files) == 0 {
		return false, nil
	}

	trashed := make([]string, len(files))
	for i, f := range files {
		dir := filepath.Join(s.legacyRoot, chunkTrashDirName)
		if f.drive >= 0 {
			dir = filepath.Join(s.chunksRoot(f.drive), chunkTrashDirName)
		}
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return false, fmt.Errorf("create chunk trash %s: %w", dir, err)
		}
		trashed[i] = filepath.Join(dir, filepath.Base(f.path)+"."+strconv.FormatUint(trashSeq.Add(1), 10))
	}

	moved := 0
	removed, err := RemoveChunkIfUnpinned(id, func() error {
		for i, f := range files {
			if err := os.Rename(f.path, trashed[i]); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("move %s to trash: %w", f.path, err)
			}
			moved++
		}
		return nil
	})

	for i, f := range files[:moved] {
		if unlinkErr := unlinkTrashedChunk(trashed[i]); unlinkErr != nil && !errors.Is(unlinkErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("unlink trashed chunk %s: %w", trashed[i], unlinkErr))
		}
		diskspace.AddUsage(-f.size)
	}
	return removed || moved > 0, err
}

func (s *LocalECChunkStore) presentRoots() []string {
	var roots []string
	for _, d := range s.set.Drives() {
		if d.Writable() && d.RootPresent() {
			roots = append(roots, s.chunksRoot(d.Index))
		}
	}
	if s.legacy.Load() {
		roots = append(roots, s.legacyRoot)
	}
	return roots
}

func (s *LocalECChunkStore) EmptyTrash() error {
	var errs []error
	for _, root := range s.presentRoots() {
		errs = append(errs, emptyTrashDir(filepath.Join(root, chunkTrashDirName)))
	}
	return errors.Join(errs...)
}

func (s *LocalECChunkStore) SweepTemps(ctx context.Context, grace time.Duration, now time.Time) (int, error) {
	total := 0
	var errs []error
	for _, root := range s.presentRoots() {
		n, err := sweepStaleTemps(ctx, root, grace, now)
		total += n
		errs = append(errs, err)
	}
	return total, errors.Join(errs...)
}

func (s *LocalECChunkStore) Drives() []DriveStatus {
	out := make([]DriveStatus, 0, s.set.Total())
	for _, d := range s.set.Drives() {
		status := DriveStatus{
			Index:      d.Index,
			Path:       d.Path(),
			ID:         d.ID(),
			State:      d.State().String(),
			FreeBytes:  -1,
			TotalBytes: -1,
			LastError:  d.LastError(),
		}
		if d.State() != driveset.StateOffline {
			status.FreeBytes = sysinfo.DiskFreeBytes(d.Path())
			status.TotalBytes = sysinfo.DiskTotalBytes(d.Path())
		}
		out = append(out, status)
	}
	return out
}
