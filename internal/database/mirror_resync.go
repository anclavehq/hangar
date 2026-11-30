package database

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/phuslu/log"
)

const (
	copyCheckInterval = time.Second
	resyncBackoff     = 15 * time.Second
	replayLimitBytes  = 64 << 20
	joinBelowEntries  = 64
	maxResyncAttempts = 3
)

var errReplayOverflow = errors.New("writes outpaced the metadata copy rebuild")

type replayEntry struct {
	seq  uint64
	repr []byte
}

// replayCapture keeps the batches committed while a copy is rebuilt, so the rebuilt copy catches
// up without stopping writes. It exists only during a rebuild.
type replayCapture struct {
	entries  []replayEntry
	bytes    int
	overflow bool
}

func (c *replayCapture) add(seq uint64, repr []byte, limit int) {
	if c.overflow {
		return
	}
	if c.bytes+len(repr) > limit {
		c.overflow = true
		c.entries = nil
		return
	}
	c.entries = append(c.entries, replayEntry{seq: seq, repr: repr})
	c.bytes += len(repr)
}

func (c *replayCapture) take() ([]replayEntry, bool) {
	entries := c.entries
	c.entries = nil
	c.bytes = 0
	return entries, c.overflow
}

func (m *mirror) run(ctx context.Context) {
	defer close(m.stopped)

	ticker := time.NewTicker(copyCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.kick:
		}

		m.rejoinLast()
		m.checkCopies()
		m.resyncPending(ctx)
	}
}

// Kick asks the mirror to look at its copies now, for instance after a drive was replaced.
func (p *PebbleDB) Kick() {
	if p != nil && p.mirror != nil {
		p.mirror.wake()
	}
}

// checkCopies retires a live copy whose drive went offline or whose directory vanished: a wiped
// drive keeps taking writes into deleted files until Pebble opens a new one.
func (m *mirror) checkCopies() {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	var gone []*mirrorCopy
	for _, c := range m.live {
		reason := ""
		if !m.drives.DriveWritable(c.drive) {
			reason = "drive offline"
		} else if _, err := os.Stat(copyDir(m.drives.DriveRoot(c.drive))); err != nil {
			reason = err.Error()
		}
		if reason == "" {
			continue
		}

		c.lastErr = reason
		gone = append(gone, c)
		log.Error().Int("drive", c.drive).Str("reason", reason).Msg("Metadata copy lost its drive and leaves the mirror")
	}
	if len(gone) == 0 {
		return
	}

	m.retire(gone, copyStale)
	if len(m.live) == 0 {
		return
	}
	if err := m.publishState(); err != nil {
		log.Error().Err(err).Msg("Could not record the metadata copies that left the mirror")
	}
}

// rejoinLast reopens the copies that took the latest write once every copy has left the mirror and
// their drives answer again. The record on the drives still names them current, since it is only
// rewritten while a copy is live, so the newest of them is trusted without a restart.
func (m *mirror) rejoinLast() {
	targets := m.takeRejoinTargets()
	if len(targets) == 0 {
		return
	}

	opened := make([]*metaCopy, len(targets))
	seqs := make([]uint64, len(targets))
	errs := make([]error, len(targets))
	for i, c := range targets {
		if c.cp != nil {
			if err := c.cp.close(); err != nil {
				log.Warn().Err(err).Int("drive", c.drive).Msg("Metadata copy did not close cleanly before it rejoins the mirror")
			}
			c.cp = nil
		}
		opened[i], seqs[i], errs[i] = m.openVerified(copyDir(m.drives.DriveRoot(c.drive)))
	}

	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	newest, found := uint64(0), false
	for i, c := range targets {
		c.state = copyStale
		if errs[i] != nil {
			c.lastErr = errs[i].Error()
			c.retryAt = m.now().Add(resyncBackoff)
			log.Error().Err(errs[i]).Int("drive", c.drive).Msg("Metadata copy that held the latest writes cannot be reopened yet")
			continue
		}
		c.cp, c.seq = opened[i], seqs[i]
		if c.seq >= m.seq && (!found || c.seq > newest) {
			newest, found = c.seq, true
		}
	}
	if !found {
		return
	}

	var live []*mirrorCopy
	for _, c := range targets {
		if c.cp != nil && c.seq == newest {
			c.state, c.lastErr = copyLive, ""
			live = append(live, c)
		}
	}
	m.seq = newest
	m.live = sortByDrive(live)
	m.lastLive = nil
	m.publishPrimary()
	log.Warn().Int("copies", len(live)).Uint64("sequence", newest).Msg("Metadata copies that held the latest writes rejoined the mirror")
	if err := m.publishState(); err != nil {
		log.Error().Err(err).Msg("Could not record the metadata copies that rejoined the mirror")
	}
}

func (m *mirror) takeRejoinTargets() []*mirrorCopy {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	if len(m.live) > 0 {
		return nil
	}

	var targets []*mirrorCopy
	for _, c := range m.lastLive {
		if c.state == copyStale && m.drives.DriveWritable(c.drive) && !m.now().Before(c.retryAt) {
			c.state = copyRebuilding
			targets = append(targets, c)
		}
	}
	return targets
}

// resyncPending rebuilds every copy that is out of the mirror while its drive is writable.
func (m *mirror) resyncPending(ctx context.Context) {
	for _, c := range m.copies {
		if ctx.Err() != nil {
			return
		}
		if !m.due(c) {
			continue
		}

		if err := m.resync(ctx, c); err != nil {
			m.commitMu.Lock()
			c.state = copyStale
			c.lastErr = err.Error()
			c.retryAt = m.now().Add(resyncBackoff)
			m.commitMu.Unlock()
			log.Error().Err(err).Int("drive", c.drive).Msg("Metadata copy rebuild failed; retrying later")
		}
	}
}

func (m *mirror) due(c *mirrorCopy) bool {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	return c.state != copyLive && len(m.live) > 0 && m.drives.DriveWritable(c.drive) && !m.now().Before(c.retryAt)
}

// resync rebuilds a copy while writes go on: a checkpoint of the primary is installed on the
// copy's drive, the batches committed since are replayed, and the copy joins the write set once
// it holds the same sequence as the others.
func (m *mirror) resync(ctx context.Context, c *mirrorCopy) error {
	m.commitMu.Lock()
	old := c.cp
	c.cp = nil
	c.state = copyRebuilding
	m.commitMu.Unlock()

	if old != nil {
		if err := old.close(); err != nil {
			log.Warn().Err(err).Int("drive", c.drive).Msg("Stale metadata copy did not close cleanly before its rebuild")
		}
	}

	var err error
	for range maxResyncAttempts {
		if err = ctx.Err(); err != nil {
			return err
		}
		err = m.resyncOnce(ctx, c)
		if !errors.Is(err, errReplayOverflow) {
			return err
		}
		log.Warn().Int("drive", c.drive).Msg("Metadata copy rebuild fell behind the writes; starting over")
	}
	return err
}

func (m *mirror) resyncOnce(ctx context.Context, c *mirrorCopy) error {
	m.commitMu.Lock()
	if len(m.live) == 0 {
		m.commitMu.Unlock()
		return ErrNoMetadataCopy
	}
	source := m.live[0].cp
	capture := &replayCapture{}
	m.capture = capture
	m.commitMu.Unlock()

	cp, err := installCheckpoint(source, m.drives.DriveRoot(c.drive), m.cacheBytes)
	if err != nil {
		m.stopCapture(capture)
		return err
	}

	if m.afterCheckpoint != nil {
		m.afterCheckpoint()
	}

	seq, err := readSeq(cp.db)
	if err == nil {
		seq, err = m.catchUp(ctx, cp, capture, seq)
	}
	if err == nil {
		err = m.join(c, cp, capture, seq)
	}
	if err != nil {
		m.stopCapture(capture)
		return errors.Join(err, cp.close())
	}
	return nil
}

func (m *mirror) stopCapture(capture *replayCapture) {
	m.commitMu.Lock()
	if m.capture == capture {
		m.capture = nil
	}
	m.commitMu.Unlock()
}

// catchUp replays captured batches outside the commit lock until a round leaves few enough for
// join to replay under the lock: steady writes never let the capture run empty.
func (m *mirror) catchUp(ctx context.Context, cp *metaCopy, capture *replayCapture, seq uint64) (uint64, error) {
	for {
		if err := ctx.Err(); err != nil {
			return seq, err
		}

		m.commitMu.Lock()
		entries, overflow := capture.take()
		m.commitMu.Unlock()

		if overflow {
			return seq, errReplayOverflow
		}
		if len(entries) == 0 {
			return seq, nil
		}

		var err error
		if seq, err = m.replay(cp, entries, seq); err != nil {
			return seq, err
		}
		if m.afterReplay != nil {
			m.afterReplay()
		}
		if len(entries) < joinBelowEntries {
			return seq, nil
		}
	}
}

func (m *mirror) replay(cp *metaCopy, entries []replayEntry, seq uint64) (uint64, error) {
	for _, e := range entries {
		if e.seq <= seq {
			continue
		}
		if e.seq != seq+1 {
			return seq, fmt.Errorf("metadata replay jumps from sequence %d to %d", seq, e.seq)
		}

		b := cp.db.NewBatch()
		err := b.SetRepr(e.repr)
		if err == nil {
			err = b.Commit(m.writeOpts)
		}
		closeErr := b.Close()
		if err = errors.Join(err, closeErr); err != nil {
			return seq, fmt.Errorf("replay metadata batch %d: %w", e.seq, err)
		}
		seq = e.seq
	}
	return seq, nil
}

// join replays the last captured batches under the commit lock and adds the copy to the write set.
func (m *mirror) join(c *mirrorCopy, cp *metaCopy, capture *replayCapture, seq uint64) error {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	if m.capture == capture {
		m.capture = nil
	}

	entries, overflow := capture.take()
	if overflow {
		return errReplayOverflow
	}

	seq, err := m.replay(cp, entries, seq)
	if err != nil {
		return err
	}
	if seq != m.seq {
		return fmt.Errorf("rebuilt metadata copy reached sequence %d, the mirror is at %d", seq, m.seq)
	}
	if len(m.live) == 0 {
		return ErrNoMetadataCopy
	}

	c.cp, c.seq, c.state, c.lastErr, c.retryAt = cp, seq, copyLive, "", time.Time{}
	m.live = sortByDrive(append(m.live, c))
	m.publishPrimary()
	if err := m.publishState(); err != nil {
		log.Error().Err(err).Int("drive", c.drive).Msg("Rebuilt metadata copy joined, but the mirror state was not recorded")
	}

	log.Info().Int("drive", c.drive).Uint64("sequence", seq).Int("live", len(m.live)).Msg("Metadata copy rebuilt and back in the mirror")
	return nil
}
