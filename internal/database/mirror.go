package database

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/memlimit"
)

var (
	ErrNoMetadataCopy   = errors.New("no metadata copy is available")
	ErrForeignMetadata  = errors.New("metadata copy belongs to another drive set")
	ErrMetadataConflict = errors.New("metadata store and metadata copies conflict")
	ErrMetadataBehind   = errors.New("the metadata copies holding the latest writes are unavailable")
	// ErrMetadataUnrecorded reports a write the live copies hold and serve, left unacknowledged
	// because no drive took the record of which copies are current: undoing it would fail the same way.
	ErrMetadataUnrecorded = fmt.Errorf("write applied but the record of current metadata copies could not be written: %w", ErrNoMetadataCopy)
	errEncodeBatch        = errors.New("encode metadata batch")
)

var (
	mirrorSeqKey = []byte("\x00mirror:seq")
	mirrorSetKey = []byte("\x00mirror:set")
)

// MirrorDrives is the drive set the metadata copies live on.
type MirrorDrives interface {
	SetID() string
	DriveCount() int
	DriveRoot(index int) string
	DriveID(index int) string
	DriveWritable(index int) bool
	ReportDriveError(index int, err error)
}

type MirrorOptions struct {
	Drives     MirrorDrives
	Copies     int
	SyncWrites bool
	// LegacyStore is the single-directory store migrated onto the copies on first start.
	LegacyStore string
}

type copyState int

const (
	copyLive copyState = iota
	copyStale
	copyMissing
	copyRebuilding
)

const CopyOnline = "online"

func (s copyState) String() string {
	switch s {
	case copyLive:
		return CopyOnline
	case copyStale:
		return "stale"
	case copyMissing:
		return "missing"
	case copyRebuilding:
		return "rebuilding"
	default:
		return "unknown"
	}
}

type mirrorCopy struct {
	drive   int
	cp      *metaCopy
	state   copyState
	seq     uint64
	lastErr string
	retryAt time.Time

	unreadable bool
}

type commitRequest struct {
	ops    []BatchOp
	ranges []keyRange
	signal chan bool
	err    error
}

type mirror struct {
	drives     MirrorDrives
	writeOpts  *pebble.WriteOptions
	cacheBytes int64
	owner      *PebbleDB
	now        func() time.Time

	closed  atomic.Bool
	writers *closeGate

	queueMu sync.Mutex
	queue   []*commitRequest
	leading bool

	commitMu sync.Mutex
	copies   []*mirrorCopy
	live     []*mirrorCopy
	seq      uint64
	stateGen uint64
	// stateDirty holds acknowledgements back until a change of the live copies is recorded.
	stateDirty bool
	capture    *replayCapture
	// lastLive holds the copies that took the latest write when every copy left the mirror.
	lastLive []*mirrorCopy

	kick    chan struct{}
	cancel  context.CancelFunc
	stopped chan struct{}

	replayLimit     int
	beforeApply     func(drive int) error
	beforeEncode    func(ops []BatchOp) error
	afterCheckpoint func()
	afterReplay     func()
}

// CopyDirs lists the metadata copy directory of every drive of a drive set. The copies sit on the
// first drives by format index, which the configured order of the drives need not follow.
func CopyDirs(roots []string) []string {
	dirs := make([]string, 0, len(roots))
	for _, root := range roots {
		dirs = append(dirs, copyDir(root))
	}
	return dirs
}

func encodeSeq(seq uint64) []byte {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], seq)
	return raw[:]
}

func readSeq(db *pebble.DB) (uint64, error) {
	val, closer, err := db.Get(mirrorSeqKey)
	if errors.Is(err, pebble.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read metadata sequence: %w", err)
	}
	defer closer.Close()

	if len(val) != 8 {
		return 0, fmt.Errorf("metadata sequence has %d bytes, want 8", len(val))
	}
	return binary.BigEndian.Uint64(val), nil
}

func readSetID(db *pebble.DB) (string, error) {
	val, closer, err := db.Get(mirrorSetKey)
	if errors.Is(err, pebble.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read metadata set id: %w", err)
	}
	defer closer.Close()
	return string(val), nil
}

func newMirror(opts MirrorOptions) *mirror {
	m := &mirror{
		drives:      opts.Drives,
		writeOpts:   writeOptions(opts.SyncWrites),
		cacheBytes:  blockCacheSize(memlimit.Effective()),
		now:         time.Now,
		writers:     newCloseGate(),
		replayLimit: replayLimitBytes,
		kick:        make(chan struct{}, 1),
		stopped:     make(chan struct{}),
	}
	for i := range opts.Copies {
		m.copies = append(m.copies, &mirrorCopy{drive: i, state: copyMissing})
	}
	return m
}

// OpenMirror opens the metadata copies of a drive set, brings every reachable copy level with the
// most recent one and returns a store that writes to all of them.
func OpenMirror(ctx context.Context, opts MirrorOptions) (*PebbleDB, error) {
	p, err := openMirror(ctx, opts)
	if err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	p.mirror.cancel = cancel
	go p.mirror.run(runCtx)
	return p, nil
}

func openMirror(ctx context.Context, opts MirrorOptions) (*PebbleDB, error) {
	if opts.Copies < 2 || opts.Copies > opts.Drives.DriveCount() {
		return nil, fmt.Errorf("metadata copies must be between 2 and %d (got %d)", opts.Drives.DriveCount(), opts.Copies)
	}

	m := newMirror(opts)
	p := &PebbleDB{writeOpts: m.writeOpts, mirror: m}
	m.owner = p

	if err := m.reconcile(ctx, opts.LegacyStore); err != nil {
		return nil, errors.Join(err, m.closeCopies())
	}
	return p, nil
}

// commit applies one write to every live copy and returns once all of them hold it. Concurrent
// writes are grouped into one batch, so every copy receives the same batches in the same order.
func (m *mirror) commit(op string, ops []BatchOp, ranges []keyRange) error {
	slot, err := m.writers.enter(op)
	if err != nil {
		return err
	}
	defer m.writers.leave(slot)

	req := &commitRequest{ops: ops, ranges: ranges, signal: make(chan bool, 1)}

	m.queueMu.Lock()
	m.queue = append(m.queue, req)
	leader := !m.leading
	m.leading = true
	m.queueMu.Unlock()

	if leader || <-req.signal {
		m.lead(req)
	}
	if req.err != nil {
		return fmt.Errorf("%s: %w", op, req.err)
	}
	return nil
}

func (m *mirror) lead(self *commitRequest) {
	m.queueMu.Lock()
	group := m.queue
	m.queue = nil
	m.queueMu.Unlock()

	err := m.commitGroup(group)
	for _, r := range group {
		r.err = err
		// One request that cannot be encoded must not fail the others grouped with it.
		if errors.Is(err, errEncodeBatch) && len(group) > 1 {
			r.err = m.commitGroup([]*commitRequest{r})
		}
		if r != self {
			r.signal <- false
		}
	}

	m.queueMu.Lock()
	if len(m.queue) == 0 {
		m.leading = false
		m.queueMu.Unlock()
		return
	}
	next := m.queue[0]
	m.queueMu.Unlock()
	next.signal <- true
}

func (m *mirror) commitGroup(group []*commitRequest) error {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	live := m.live
	if len(live) == 0 {
		return ErrNoMetadataCopy
	}

	seq := m.seq + 1
	batches := make([]*pebble.Batch, len(live))
	defer func() {
		for _, b := range batches {
			if b != nil {
				_ = b.Close() // a closed batch only returns its buffer to the pool
			}
		}
	}()

	first := live[0].cp.db.NewBatch()
	batches[0] = first
	for _, r := range group {
		if err := m.encode(first, r); err != nil {
			return fmt.Errorf("%w: %w", errEncodeBatch, err)
		}
	}
	if err := first.Set(mirrorSeqKey, encodeSeq(seq), nil); err != nil {
		return fmt.Errorf("encode metadata sequence: %w", err)
	}

	repr := first.Repr()
	for i := 1; i < len(live); i++ {
		b := live[i].cp.db.NewBatch()
		batches[i] = b
		if err := b.SetRepr(slices.Clone(repr)); err != nil {
			return fmt.Errorf("copy metadata batch: %w", err)
		}
	}
	if m.capture != nil {
		m.capture.add(seq, slices.Clone(repr), m.replayLimit)
	}

	errs := m.applyAll(live, batches)

	var failed []*mirrorCopy
	for i, err := range errs {
		if err != nil {
			live[i].lastErr = err.Error()
			failed = append(failed, live[i])
			m.drives.ReportDriveError(live[i].drive, err)
			log.Error().Err(err).Int("drive", live[i].drive).Uint64("sequence", seq).Msg("Metadata copy failed a write and leaves the mirror")
		}
	}
	if len(failed) == len(live) {
		if m.capture != nil {
			m.capture.overflow = true
		}
		m.retire(failed, copyStale)
		return fmt.Errorf("%w: every copy failed the write: %w", ErrNoMetadataCopy, errors.Join(errs...))
	}

	m.seq = seq
	if len(failed) > 0 {
		m.retire(failed, copyStale)
	}
	for _, c := range m.live {
		c.seq = seq
	}
	if len(failed) == 0 && !m.stateDirty {
		return nil
	}
	if err := m.publishState(); err != nil {
		return fmt.Errorf("%w: %w", ErrMetadataUnrecorded, err)
	}
	return nil
}

func (m *mirror) encode(b *pebble.Batch, r *commitRequest) error {
	if m.beforeEncode != nil {
		if err := m.beforeEncode(r.ops); err != nil {
			return err
		}
	}
	return encodeOps(b, r.ops, r.ranges)
}

func (m *mirror) applyAll(live []*mirrorCopy, batches []*pebble.Batch) []error {
	errs := make([]error, len(live))
	// An unsynced commit only copies into memory: running the copies in turn costs less than
	// starting goroutines for them, measured with BenchmarkMetadataCommit.
	if len(live) == 1 || !m.writeOpts.Sync {
		for i := range live {
			errs[i] = m.apply(live[i], batches[i])
		}
		return errs
	}

	var wg sync.WaitGroup
	for i := 1; i < len(live); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = m.apply(live[i], batches[i])
		}()
	}
	errs[0] = m.apply(live[0], batches[0])
	wg.Wait()
	return errs
}

func (m *mirror) apply(c *mirrorCopy, b *pebble.Batch) error {
	if m.beforeApply != nil {
		if err := m.beforeApply(c.drive); err != nil {
			return err
		}
	}
	return b.Commit(m.writeOpts)
}

func (m *mirror) syncWAL() error {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	if len(m.live) == 0 {
		return ErrNoMetadataCopy
	}
	for _, c := range m.live {
		if err := c.cp.db.LogData(nil, pebble.Sync); err != nil {
			return fmt.Errorf("sync metadata copy on drive %d: %w", c.drive, err)
		}
	}
	return nil
}

// retire drops copies from the write set; the caller holds commitMu. Reads move to the next live
// copy before the retired one can close.
func (m *mirror) retire(copies []*mirrorCopy, state copyState) {
	for _, c := range copies {
		c.state = state
		c.retryAt = time.Time{}
	}
	previous := m.live
	m.live = slices.DeleteFunc(slices.Clone(m.live), func(c *mirrorCopy) bool { return slices.Contains(copies, c) })
	if len(m.live) == 0 && len(previous) > 0 {
		m.lastLive = previous
	}
	m.publishPrimary()
	m.wake()
}

func (m *mirror) publishPrimary() {
	if len(m.live) == 0 {
		m.owner.primary.Store(nil)
		return
	}
	m.owner.primary.Store(m.live[0].cp)
}

func (m *mirror) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// failedRead retires the copy that failed a read with an error other than a missing key, and
// reports whether the read is worth trying on another copy.
func (m *mirror) failedRead(c *metaCopy, err error) bool {
	if err == nil || errors.Is(err, pebble.ErrNotFound) || errors.Is(err, ErrClosed) || m.closed.Load() {
		return false
	}

	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	for _, mc := range m.live {
		if mc.cp != c {
			continue
		}
		mc.lastErr = err.Error()
		m.drives.ReportDriveError(mc.drive, err)
		log.Error().Err(err).Int("drive", mc.drive).Msg("Metadata copy failed a read and leaves the mirror")
		m.retire([]*mirrorCopy{mc}, copyStale)
		if len(m.live) == 0 {
			return false
		}
		if stateErr := m.publishState(); stateErr != nil {
			log.Error().Err(stateErr).Msg("Could not record the metadata copy that left the mirror")
		}
		return true
	}
	return m.owner.primary.Load() != c && m.owner.primary.Load() != nil
}

func (m *mirror) writeStallStats() WriteStallStats {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	var total WriteStallStats
	for _, c := range m.live {
		s := c.cp.stalls.snapshot()
		total.Count += s.Count
		total.Total += s.Total
		total.Longest = max(total.Longest, s.Longest)
	}
	return total
}

func (m *mirror) close() error {
	if !m.closed.CompareAndSwap(false, true) {
		return nil
	}

	m.writers.shut()
	if m.cancel != nil {
		m.cancel()
		<-m.stopped
	}
	return m.closeCopies()
}

func (m *mirror) closeCopies() error {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	m.live = nil
	m.owner.primary.Store(nil)

	var errs []error
	for _, c := range m.copies {
		if c.cp == nil {
			continue
		}
		if err := c.cp.close(); err != nil {
			errs = append(errs, fmt.Errorf("close metadata copy on drive %d: %w", c.drive, err))
		}
		c.cp = nil
	}
	return errors.Join(errs...)
}

// CopyStatus describes one metadata copy for status and metrics.
type CopyStatus struct {
	Drive     int    `json:"drive"`
	Path      string `json:"path"`
	State     string `json:"state"`
	Primary   bool   `json:"primary,omitempty"`
	Sequence  uint64 `json:"sequence"`
	Lag       uint64 `json:"lag"`
	LastError string `json:"last_error,omitempty"`
}

type MirrorStatus struct {
	Copies   int          `json:"copies"`
	Live     int          `json:"live"`
	Sequence uint64       `json:"sequence"`
	Members  []CopyStatus `json:"members"`
}

// MirrorStatus reports the metadata copies, or nil when the store is a single directory.
func (p *PebbleDB) MirrorStatus() *MirrorStatus {
	if p == nil || p.mirror == nil {
		return nil
	}
	return p.mirror.status()
}

func (m *mirror) status() *MirrorStatus {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	out := &MirrorStatus{Copies: len(m.copies), Live: len(m.live), Sequence: m.seq}
	for _, c := range m.copies {
		s := CopyStatus{
			Drive:     c.drive,
			Path:      copyDir(m.drives.DriveRoot(c.drive)),
			State:     c.state.String(),
			Primary:   len(m.live) > 0 && m.live[0] == c,
			Sequence:  c.seq,
			LastError: c.lastErr,
		}
		if c.state == copyLive {
			s.Sequence = m.seq
		}
		if s.Sequence < m.seq {
			s.Lag = m.seq - s.Sequence
		}
		out.Members = append(out.Members, s)
	}
	return out
}
