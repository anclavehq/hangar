package storage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/phuslu/log"
	"github.com/zeebo/xxh3"

	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage/driveset"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

var (
	ErrDrivesUnavailable = diskspace.ErrDrivesUnavailable
	ErrChunkUnreadable   = errors.New("not enough valid shards to read the chunk")
)

const (
	// Chunks below this size are stored as parity+1 whole copies: on spinning disks one file per
	// copy costs fewer seeks and inodes than k+m small shards.
	replicaThreshold = 256 << 10

	shardSuffix   = "_s"
	replicaSuffix = "_r"
	chunksDirName = "chunks"
)

type pieceKind int

const (
	pieceShard pieceKind = iota
	pieceReplica
)

func (k pieceKind) suffix() string {
	if k == pieceReplica {
		return replicaSuffix
	}
	return shardSuffix
}

func (k pieceKind) frame() ec.Kind {
	if k == pieceReplica {
		return ec.KindReplica
	}
	return ec.KindErasure
}

// LocalECChunkStore spreads every chunk over a drive set: k data and m parity shards, one per
// drive in the order a rendezvous hash ranks the drives for the chunk id, or m+1 whole copies
// for small chunks. A chunk survives the loss of any m drives.
type LocalECChunkStore struct {
	set   *driveset.Set
	enc   *ec.Encoder
	seeds []uint64
	dirs  []*chunkDirBitmap

	legacyRoot string
	legacy     atomic.Bool
}

func NewLocalECChunkStore(set *driveset.Set, legacyRoot string) (*LocalECChunkStore, error) {
	enc, err := ec.NewEncoder(set.Data, set.Parity)
	if err != nil {
		return nil, fmt.Errorf("build encoder for drive set %s: %w", set.ID, err)
	}

	s := &LocalECChunkStore{set: set, enc: enc, legacyRoot: legacyRoot}
	for _, d := range set.Drives() {
		s.seeds = append(s.seeds, xxh3.HashString(set.ID+"|"+strconv.Itoa(d.Index)))
		s.dirs = append(s.dirs, &chunkDirBitmap{root: d.Path()})

		if d.Writable() {
			if err := os.Mkdir(filepath.Join(d.Path(), chunksDirName), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				d.ReportError(err)
			}
		}
	}

	s.legacy.Store(hasChunkFiles(legacyRoot))
	return s, nil
}

func (s *LocalECChunkStore) DriveSet() *driveset.Set {
	return s.set
}

func (s *LocalECChunkStore) pieceCount(kind pieceKind) int {
	if kind == pieceReplica {
		return s.set.Parity + 1
	}
	return s.set.Total()
}

// quorum is how many pieces must be durable before a write is acknowledged: one more than the
// minimum needed to read the chunk back, so a single later failure cannot lose an acknowledged
// write.
func (s *LocalECChunkStore) quorum(kind pieceKind) int {
	if kind == pieceReplica {
		return 2
	}
	return s.set.Data + 1
}

func kindForPayload(n int) pieceKind {
	if n < replicaThreshold {
		return pieceReplica
	}
	return pieceShard
}

func mix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

// placement ranks the drives for a chunk; piece i lives on drive placement[i].
func (s *LocalECChunkStore) placement(id string) []int {
	h := xxh3.HashString(id)

	type scored struct {
		score uint64
		index int
	}
	ranked := make([]scored, len(s.seeds))
	for i, seed := range s.seeds {
		ranked[i] = scored{score: mix64(h ^ seed), index: i}
	}
	slices.SortFunc(ranked, func(a, b scored) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return a.index - b.index
	})

	out := make([]int, len(ranked))
	for i, r := range ranked {
		out[i] = r.index
	}
	return out
}

func (s *LocalECChunkStore) chunkDir(drive int, id string) string {
	return s.set.Drive(drive).Path() + "/" + chunksDirName + "/" + id[:2] + "/" + id[2:4]
}

func (s *LocalECChunkStore) piecePath(drive int, id string, kind pieceKind, piece int) string {
	return s.chunkDir(drive, id) + "/" + id + kind.suffix() + strconv.Itoa(piece)
}

func (s *LocalECChunkStore) legacyPath(id string) string {
	return s.legacyRoot + "/" + id[:2] + "/" + id[2:4] + "/" + id
}

func validateECChunkID(id string) error {
	if _, _, err := ParseChunkID(id); err != nil {
		return err
	}
	return nil
}

type piece struct {
	header ec.ShardHeader
	body   []byte
	buf    *[]byte
}

var pieceBufs sync.Pool

func getPieceBuf(n int) *[]byte {
	if v, ok := pieceBufs.Get().(*[]byte); ok && cap(*v) >= n {
		*v = (*v)[:n]
		return v
	}
	b := make([]byte, n)
	return &b
}

func putPieceBuf(b *[]byte) {
	if b != nil {
		pieceBufs.Put(b)
	}
}

type pieceStatus int

const (
	pieceValid pieceStatus = iota
	pieceAbsent
	pieceCorrupt
	pieceUnreachable
)

// readPiece loads and checks one piece file. A damaged file is reported as corrupt and a
// missing one as absent; only failures of the drive itself count against the drive.
func (s *LocalECChunkStore) readPiece(drive int, id string, kind pieceKind, index int) (piece, pieceStatus) {
	d := s.set.Drive(drive)
	if d.State() == driveset.StateOffline {
		return piece{}, pieceUnreachable
	}

	path := s.piecePath(drive, id, kind, index)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return piece{}, pieceAbsent
		}
		d.ReportError(err)
		return piece{}, pieceUnreachable
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		d.ReportError(err)
		return piece{}, pieceUnreachable
	}

	buf := getPieceBuf(int(info.Size()))
	if _, err := io.ReadFull(readAhead(f), *buf); err != nil {
		putPieceBuf(buf)
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return piece{}, pieceCorrupt
		}
		d.ReportError(err)
		return piece{}, pieceUnreachable
	}
	d.ReportSuccess()

	header, body, err := ec.ParseShard(*buf)
	if err == nil && (header.Kind != kind.frame() || header.Index != index || header.Data != s.set.Data || header.Parity != s.set.Parity) {
		err = fmt.Errorf("%w: header %+v does not match its place", ec.ErrCorruptShard, header)
	}
	if err != nil {
		putPieceBuf(buf)
		log.Warn().Err(err).Str("path", path).Msg("Ignoring damaged chunk shard")
		return piece{}, pieceCorrupt
	}

	return piece{header: header, body: body, buf: buf}, pieceValid
}

type pieceSet struct {
	kind   pieceKind
	pieces []piece
	status []pieceStatus
}

func (p *pieceSet) release() {
	for _, pc := range p.pieces {
		putPieceBuf(pc.buf)
	}
}

func (p *pieceSet) valid() int {
	n := 0
	for _, st := range p.status {
		if st == pieceValid {
			n++
		}
	}
	return n
}

func (p *pieceSet) found() bool {
	for _, st := range p.status {
		if st == pieceValid || st == pieceCorrupt {
			return true
		}
	}
	return false
}

func (s *LocalECChunkStore) newPieceSet(kind pieceKind) *pieceSet {
	n := s.pieceCount(kind)
	set := &pieceSet{kind: kind, pieces: make([]piece, n), status: make([]pieceStatus, n)}
	for i := range set.status {
		set.status[i] = pieceAbsent
	}
	return set
}

func (s *LocalECChunkStore) readPieces(id string, order []int, set *pieceSet, indexes []int) {
	if len(indexes) == 1 {
		i := indexes[0]
		set.pieces[i], set.status[i] = s.readPiece(order[i], id, set.kind, i)
		return
	}

	var wg sync.WaitGroup
	for _, i := range indexes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			set.pieces[i], set.status[i] = s.readPiece(order[i], id, set.kind, i)
		}(i)
	}
	wg.Wait()
}

func indexRange(from, to int) []int {
	out := make([]int, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
}

func (p *pieceSet) indexesWith(status pieceStatus, not bool) []int {
	var out []int
	for i, st := range p.status {
		if (st == status) != not {
			out = append(out, i)
		}
	}
	return out
}

// loadForRead reads just enough to return the chunk: the k data shards when they are all
// healthy, every other shard only when one of them is not.
func (s *LocalECChunkStore) loadForRead(id string, order []int) (*pieceSet, error) {
	shards := s.newPieceSet(pieceShard)
	s.readPieces(id, order, shards, indexRange(0, s.set.Data))
	if shards.valid() == s.set.Data {
		return shards, nil
	}

	if !shards.found() {
		replicas := s.newPieceSet(pieceReplica)
		for i := range replicas.status {
			s.readPieces(id, order, replicas, []int{i})
			if replicas.status[i] == pieceValid {
				shards.release()
				return replicas, nil
			}
		}
		if replicas.found() {
			shards.release()
			return nil, fmt.Errorf("chunk %s: %w: no valid copy", id, ErrChunkUnreadable)
		}
	}

	s.readPieces(id, order, shards, indexRange(s.set.Data, s.set.Total()))
	if !shards.found() {
		return nil, ErrChunkNotFound
	}
	if shards.valid() < s.set.Data {
		shards.release()
		return nil, fmt.Errorf("chunk %s: %w: %d of %d shards valid, %d needed", id, ErrChunkUnreadable, shards.valid(), s.set.Total(), s.set.Data)
	}
	return shards, nil
}

// dataSlices returns the chunk payload as consecutive slices, rebuilding missing data shards
// from parity when needed.
func (s *LocalECChunkStore) dataSlices(set *pieceSet) ([][]byte, int64, error) {
	if set.kind == pieceReplica {
		for i, st := range set.status {
			if st == pieceValid {
				pc := set.pieces[i]
				return [][]byte{pc.body}, pc.header.PayloadLen, nil
			}
		}
		return nil, 0, ErrChunkUnreadable
	}

	var payloadLen int64 = -1
	var size = -1
	shards := make([][]byte, s.set.Total())
	for i, st := range set.status {
		if st != pieceValid {
			continue
		}
		pc := set.pieces[i]
		if payloadLen >= 0 && (pc.header.PayloadLen != payloadLen || len(pc.body) != size) {
			return nil, 0, fmt.Errorf("%w: shards disagree on the chunk size", ErrChunkUnreadable)
		}
		payloadLen, size = pc.header.PayloadLen, len(pc.body)
		shards[i] = pc.body
	}

	if int64(size)*int64(s.set.Data) < payloadLen {
		return nil, 0, fmt.Errorf("%w: shards hold less than the payload", ErrChunkUnreadable)
	}

	if slices.ContainsFunc(shards[:s.set.Data], func(b []byte) bool { return b == nil }) {
		if err := s.enc.ReconstructData(shards); err != nil {
			return nil, 0, fmt.Errorf("%w: %v", ErrChunkUnreadable, err)
		}
	}

	out := make([][]byte, 0, s.set.Data)
	remaining := payloadLen
	for _, shard := range shards[:s.set.Data] {
		if remaining <= 0 {
			break
		}
		take := min(int64(len(shard)), remaining)
		out = append(out, shard[:take])
		remaining -= take
	}
	return out, payloadLen, nil
}

type piecesReader struct {
	parts [][]byte
	set   *pieceSet
}

func (r *piecesReader) Read(p []byte) (int, error) {
	for len(r.parts) > 0 && len(r.parts[0]) == 0 {
		r.parts = r.parts[1:]
	}
	if len(r.parts) == 0 {
		return 0, io.EOF
	}

	n := copy(p, r.parts[0])
	r.parts[0] = r.parts[0][n:]
	return n, nil
}

func (r *piecesReader) Close() error {
	r.parts = nil
	if r.set != nil {
		r.set.release()
		r.set = nil
	}
	return nil
}

func (s *LocalECChunkStore) OpenRaw(id string) (io.ReadCloser, error) {
	if err := validateECChunkID(id); err != nil {
		return nil, err
	}

	set, err := s.loadForRead(id, s.placement(id))
	if err != nil && s.legacy.Load() {
		rc, legacyErr := s.openLegacy(id)
		if legacyErr == nil || errors.Is(err, ErrChunkNotFound) {
			return rc, legacyErr
		}
	}
	if err != nil {
		return nil, err
	}

	parts, _, err := s.dataSlices(set)
	if err != nil {
		set.release()
		return nil, fmt.Errorf("chunk %s: %w", id, err)
	}
	return &piecesReader{parts: parts, set: set}, nil
}

func (s *LocalECChunkStore) openLegacy(id string) (io.ReadCloser, error) {
	f, err := os.Open(s.legacyPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrChunkNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open chunk %s: %w", id, err)
	}
	return readAhead(f), nil
}

// presentPieces stats every piece of a chunk; it never reads them.
func (s *LocalECChunkStore) presentPieces(id string, order []int, kind pieceKind) []bool {
	present := make([]bool, s.pieceCount(kind))
	for i := range present {
		if s.set.Drive(order[i]).State() == driveset.StateOffline {
			continue
		}
		_, err := os.Stat(s.piecePath(order[i], id, kind, i))
		present[i] = err == nil
	}
	return present
}

// validPieces reads every piece of a chunk and reports the ones whose frame and checksum hold.
func (s *LocalECChunkStore) validPieces(id string, order []int, kind pieceKind) []bool {
	set := s.newPieceSet(kind)
	s.readPieces(id, order, set, indexRange(0, s.pieceCount(kind)))
	defer set.release()

	valid := make([]bool, len(set.status))
	for i, st := range set.status {
		valid[i] = st == pieceValid
	}
	return valid
}

func countTrue(flags []bool) int {
	n := 0
	for _, f := range flags {
		if f {
			n++
		}
	}
	return n
}

func (s *LocalECChunkStore) Exists(id string) (bool, error) {
	if err := validateECChunkID(id); err != nil {
		return false, err
	}

	order := s.placement(id)
	if countTrue(s.presentPieces(id, order, pieceShard)) >= s.set.Data {
		return true, nil
	}
	if countTrue(s.presentPieces(id, order, pieceReplica)) > 0 {
		return true, nil
	}
	if !s.legacy.Load() {
		return false, nil
	}

	_, err := os.Stat(s.legacyPath(id))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("stat chunk %s: %w", id, err)
}

func (s *LocalECChunkStore) PutRaw(id string, payload []byte) error {
	if err := validateECChunkID(id); err != nil {
		return err
	}

	sink := newECChunkSink(s)
	if err := sink.put(id, payload, func() {}); err != nil {
		return err
	}
	return sink.flush()
}

type pieceFile struct {
	drive int
	path  string
	size  int64
}

func (s *LocalECChunkStore) existingFiles(id string) []pieceFile {
	order := s.placement(id)

	var files []pieceFile
	for _, kind := range []pieceKind{pieceShard, pieceReplica} {
		for i := 0; i < s.pieceCount(kind); i++ {
			if s.set.Drive(order[i]).State() == driveset.StateOffline {
				continue
			}
			path := s.piecePath(order[i], id, kind, i)
			if info, err := os.Lstat(path); err == nil {
				files = append(files, pieceFile{drive: order[i], path: path, size: info.Size()})
			}
		}
	}
	return files
}

func (s *LocalECChunkStore) Delete(id string) error {
	if err := validateECChunkID(id); err != nil {
		return err
	}

	var errs []error
	for _, f := range s.existingFiles(id) {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.set.Drive(f.drive).ReportError(err)
			errs = append(errs, fmt.Errorf("remove %s: %w", f.path, err))
			continue
		}
		diskspace.AddUsage(-f.size)
	}

	if s.legacy.Load() {
		if err := os.Remove(s.legacyPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove legacy chunk %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func hasChunkFiles(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir
		}
		if d.IsDir() {
			if path != root && d.Name()[0] == '.' {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name()[0] != '.' {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
