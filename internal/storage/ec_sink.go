package storage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

type placedChunk struct {
	id      string
	kind    pieceKind
	order   []int
	durable []bool
}

func (p *placedChunk) missing() []int {
	var out []int
	for i, ok := range p.durable {
		if !ok {
			out = append(out, i)
		}
	}
	return out
}

// ecChunkSink writes the chunks of one object to a drive set. Pieces of a chunk go to their
// drives in parallel; flush syncs the touched directories of every drive and fails unless every
// chunk kept its write quorum, then records the pieces still missing for the healer.
type ecChunkSink struct {
	store   *LocalECChunkStore
	slots   chan struct{}
	pending sync.WaitGroup

	mu     sync.Mutex
	errs   []error
	dirs   []dirSyncSet
	chunks []*placedChunk
}

func newECChunkSink(store *LocalECChunkStore) *ecChunkSink {
	dirs := make([]dirSyncSet, store.set.Total())
	for i := range dirs {
		dirs[i] = dirSyncSet{}
	}
	return &ecChunkSink{store: store, slots: make(chan struct{}, chunkSyncParallelism), dirs: dirs}
}

func (s *ecChunkSink) open(id string) (io.ReadCloser, error) {
	rc, err := s.store.OpenRaw(id)
	if errors.Is(err, ErrChunkUnreadable) {
		return nil, ErrChunkNotFound
	}
	return rc, err
}

func (s *ecChunkSink) put(id string, payload []byte, release func()) error {
	if err := s.firstErr(); err != nil {
		release()
		return err
	}

	kind := kindForPayload(len(payload))
	present := make([]bool, s.store.pieceCount(kind))
	return s.write(id, kind, payload, present, release)
}

// reuse completes an identical chunk that is already stored, so the object is never
// acknowledged on a chunk below its write quorum. Only pieces whose checksum holds count as
// durable; the others are written again. Lost pieces are rebuilt from the stored
// payload, not the one at hand: the same plaintext may have been stored with another encoding,
// compressed or not, and shards of two encodings never decode together.
func (s *ecChunkSink) reuse(id string, payload []byte) error {
	kind := kindForPayload(len(payload))
	order := s.store.placement(id)
	present := s.store.validPieces(id, order, kind)

	if countTrue(present) == len(present) {
		s.mu.Lock()
		for i := range present {
			s.dirs[order[i]].add(s.store.chunkDir(order[i], id))
		}
		s.mu.Unlock()
		return nil
	}

	stored, err := s.store.readStored(id)
	if err != nil {
		return err
	}
	kind = kindForPayload(len(stored))
	present = s.store.validPieces(id, order, kind)

	if err := s.write(id, kind, stored, present, func() {}); err != nil {
		return err
	}
	s.pending.Wait()
	return s.firstErr()
}

func (s *LocalECChunkStore) readStored(id string) ([]byte, error) {
	rc, err := s.OpenRaw(id)
	if err != nil {
		return nil, fmt.Errorf("open stored chunk %s: %w", id, err)
	}
	defer rc.Close()

	stored, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read stored chunk %s: %w", id, err)
	}
	return stored, nil
}

func (s *ecChunkSink) write(id string, kind pieceKind, payload []byte, present []bool, release func()) error {
	order := s.store.placement(id)
	bodies, buf, err := s.store.pieceBodies(kind, payload)
	if err != nil {
		release()
		return err
	}

	held := func() {
		putPieceBuf(buf)
		release()
	}

	chunk := &placedChunk{id: id, kind: kind, order: order, durable: present}
	s.slots <- struct{}{}
	s.pending.Add(1)

	go func() {
		defer s.pending.Done()
		defer func() { <-s.slots }()
		defer held()

		s.store.writePieces(id, chunk, bodies, int64(len(payload)), func(drive int, dir string) {
			s.mu.Lock()
			s.dirs[drive].add(dir)
			s.mu.Unlock()
		})

		s.mu.Lock()
		s.chunks = append(s.chunks, chunk)
		s.mu.Unlock()

		if got := countTrue(chunk.durable); got < s.store.quorum(kind) {
			s.fail(fmt.Errorf("chunk %s: %w: %d of %d pieces written, %d required", id, ErrDrivesUnavailable, got, len(chunk.durable), s.store.quorum(kind)))
		}
	}()
	return nil
}

func (s *ecChunkSink) flush() error {
	s.pending.Wait()
	if err := s.firstErr(); err != nil {
		return err
	}

	failed := s.store.syncDriveDirs(s.dirs)
	if len(failed) > 0 {
		for _, chunk := range s.chunks {
			for i, drive := range chunk.order[:len(chunk.durable)] {
				if failed[drive] {
					chunk.durable[i] = false
				}
			}
			if got := countTrue(chunk.durable); got < s.store.quorum(chunk.kind) {
				return fmt.Errorf("chunk %s: %w: %d pieces durable after directory sync, %d required", chunk.id, ErrDrivesUnavailable, got, s.store.quorum(chunk.kind))
			}
		}
	}

	return recordDegraded(s.chunks)
}

func (s *ecChunkSink) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs = append(s.errs, err)
}

func (s *ecChunkSink) firstErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return errors.Join(s.errs...)
}

// pieceBodies returns what each piece stores, in a pooled buffer the caller hands back with
// putPieceBuf once written: the payload copied once for every copy of a small chunk, or the k+m
// encoded shards. The caller's payload is free for reuse as soon as it returns.
func (s *LocalECChunkStore) pieceBodies(kind pieceKind, payload []byte) ([][]byte, *[]byte, error) {
	if kind == pieceReplica {
		buf := getPieceBuf(len(payload))
		copy(*buf, payload)

		bodies := make([][]byte, s.pieceCount(kind))
		for i := range bodies {
			bodies[i] = *buf
		}
		return bodies, buf, nil
	}

	buf := getPieceBuf(s.enc.ShardSize(len(payload)) * s.enc.Total())
	shards, err := s.enc.EncodeInto(*buf, payload)
	if err != nil {
		putPieceBuf(buf)
		return nil, nil, fmt.Errorf("encode chunk: %w", err)
	}
	return shards, buf, nil
}

// writePieces writes every piece not yet durable to its drive, in parallel, and marks the ones
// that landed.
func (s *LocalECChunkStore) writePieces(id string, chunk *placedChunk, bodies [][]byte, payloadLen int64, touched func(drive int, dir string)) {
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for i := range chunk.durable {
		if chunk.durable[i] {
			continue
		}
		drive := chunk.order[i]
		if !s.set.Drive(drive).Writable() {
			continue
		}

		wg.Add(1)
		go func(i, drive int) {
			defer wg.Done()

			header := ec.ShardHeader{Kind: chunk.kind.frame(), Data: s.set.Data, Parity: s.set.Parity, Index: i, PayloadLen: payloadLen}
			dir, err := s.writePiece(drive, id, chunk.kind, header, bodies[i])
			if err != nil {
				s.set.Drive(drive).ReportError(err)
				return
			}
			s.set.Drive(drive).ReportSuccess()
			touched(drive, dir)

			mu.Lock()
			chunk.durable[i] = true
			mu.Unlock()
		}(i, drive)
	}
	wg.Wait()
}

func (s *LocalECChunkStore) writePiece(drive int, id string, kind pieceKind, header ec.ShardHeader, body []byte) (string, error) {
	frame, err := header.Frame(body)
	if err != nil {
		return "", err
	}

	dir := s.chunkDir(drive, id)
	created, err := s.ensurePieceDir(drive, id, dir)
	if err != nil {
		return "", err
	}

	tmp, err := writePieceTemp(dir, frame[:], body)
	if errors.Is(err, fs.ErrNotExist) {
		s.dirs[drive].forget(id)
		if created, err = s.ensurePieceDir(drive, id, dir); err == nil {
			tmp, err = writePieceTemp(dir, frame[:], body)
		}
	}
	if err != nil {
		return "", err
	}

	if err := commitChunkTemp(tmp, s.piecePath(drive, id, kind, header.Index), len(frame)+len(body)); err != nil {
		return "", err
	}

	if len(created) > 0 {
		var errs []error
		for _, d := range created {
			errs = append(errs, syncChunkDirIfDurable(d))
		}
		if err := errors.Join(errs...); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func syncChunkDirIfDurable(dir string) error {
	if !config.SyncWrites() {
		return nil
	}
	return syncChunkDir(dir)
}

// ensurePieceDir creates the hash-prefix levels under <drive>/chunks, and <drive>/chunks itself
// only while the drive still carries its format: a wiped or unmounted drive fails instead of
// filling the parent filesystem. It returns the parents whose entries changed.
func (s *LocalECChunkStore) ensurePieceDir(drive int, id, dir string) ([]string, error) {
	if s.dirs[drive].contains(id) {
		return nil, nil
	}

	root := filepath.Dir(filepath.Dir(dir))
	levels := []string{filepath.Dir(dir), dir}
	if s.set.Drive(drive).RootPresent() {
		levels = append([]string{root}, levels...)
	}

	var created []string
	for _, d := range levels {
		err := os.Mkdir(d, 0o755)
		if err == nil {
			created = append(created, filepath.Dir(d))
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("create chunk dir %s: %w", d, err)
		}
	}

	s.dirs[drive].remember(id)
	return created, nil
}

func writePieceTemp(dir string, header, body []byte) (*os.File, error) {
	tmp, err := os.CreateTemp(dir, chunkTempPrefix+"*"+chunkTempSuffix)
	if err != nil {
		return nil, fmt.Errorf("create temp shard in %s: %w", dir, err)
	}

	if _, err := tmp.Write(header); err == nil {
		_, err = tmp.Write(body)
	}
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, fmt.Errorf("write temp shard %s: %w", tmp.Name(), err)
	}
	return tmp, nil
}

// syncDriveDirs syncs the directories each drive touched, drives in parallel, and returns the
// drives whose sync failed.
func (s *LocalECChunkStore) syncDriveDirs(dirs []dirSyncSet) map[int]bool {
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed map[int]bool
	)

	for drive, set := range dirs {
		if len(set) == 0 {
			continue
		}

		wg.Add(1)
		go func(drive int, set dirSyncSet) {
			defer wg.Done()
			if err := set.sync(); err != nil {
				s.set.Drive(drive).ReportError(err)
				mu.Lock()
				if failed == nil {
					failed = map[int]bool{}
				}
				failed[drive] = true
				mu.Unlock()
			}
		}(drive, set)
	}
	wg.Wait()
	return failed
}
