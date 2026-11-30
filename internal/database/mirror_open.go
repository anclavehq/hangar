package database

import (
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

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"
)

type candidate struct {
	copy *mirrorCopy
	cp   *metaCopy
	seq  uint64
}

// reconcile opens every reachable copy and brings each one level with the most recent copy that
// the mirror state still trusts.
func (m *mirror) reconcile(ctx context.Context) error {
	state := newestState(m.drives)
	m.stateGen = state.Generation

	if err := m.openCopies(); err != nil {
		return err
	}

	source, err := m.chooseSource(state)
	if err != nil {
		return err
	}
	if source == nil {
		if source, err = m.createFirst(); err != nil {
			return err
		}
	}

	m.seq = source.seq
	if err := m.levelCopies(ctx, state, source); err != nil {
		return err
	}

	m.publishPrimary()
	return m.publishState()
}

func (m *mirror) openCopies() error {
	for _, c := range m.copies {
		if !m.drives.DriveWritable(c.drive) {
			c.state = copyMissing
			c.lastErr = "drive unavailable"
			continue
		}

		root := m.drives.DriveRoot(c.drive)
		if err := removeLeftovers(root); err != nil {
			return err
		}

		dir := copyDir(root)
		if !dirExists(dir) {
			c.state = copyMissing
			continue
		}

		cp, seq, err := m.openVerified(dir)
		if errors.Is(err, ErrForeignMetadata) {
			return err
		}
		if err != nil {
			c.state, c.lastErr, c.unreadable = copyStale, err.Error(), true
			log.Error().Err(err).Int("drive", c.drive).Msg("Metadata copy cannot be opened; it is rebuilt from another copy")
			continue
		}
		c.cp, c.seq, c.state = cp, seq, copyStale
	}
	return nil
}

func (m *mirror) openVerified(dir string) (*metaCopy, uint64, error) {
	cp, err := openCopy(dir, m.cacheBytes)
	if err != nil {
		return nil, 0, fmt.Errorf("open metadata copy %s: %w", dir, err)
	}

	setID, err := readSetID(cp.db)
	if err == nil && setID != m.drives.SetID() {
		err = fmt.Errorf("%w: %s carries set %q, the drives carry set %q; remove it to rebuild it", ErrForeignMetadata, dir, setID, m.drives.SetID())
	}

	var seq uint64
	if err == nil {
		seq, err = readSeq(cp.db)
	}
	if err != nil {
		return nil, 0, errors.Join(err, cp.close())
	}
	return cp, seq, nil
}

// chooseSource picks the trusted copy with the highest sequence.
func (m *mirror) chooseSource(state mirrorState) (*candidate, error) {
	var best *candidate
	var untrusted []string

	for _, c := range m.copies {
		if c.unreadable {
			untrusted = append(untrusted, strconv.Itoa(c.drive))
		}
		if c.cp == nil {
			continue
		}
		if !state.isCurrent(m.drives.DriveID(c.drive)) {
			untrusted = append(untrusted, strconv.Itoa(c.drive))
			continue
		}
		if best == nil || c.seq > best.seq {
			best = &candidate{copy: c, cp: c.cp, seq: c.seq}
		}
	}
	if best != nil {
		return best, nil
	}

	if len(untrusted) > 0 || state.Generation > 0 {
		return nil, fmt.Errorf("%w: copies on drives [%s] missed later writes; bring back the drives that held the up-to-date copies", ErrMetadataBehind, strings.Join(untrusted, ", "))
	}
	return nil, nil
}

func (m *mirror) createFirst() (*candidate, error) {
	for _, c := range m.copies {
		if !m.drives.DriveWritable(c.drive) {
			continue
		}

		cp, err := m.createEmpty(m.drives.DriveRoot(c.drive))
		if err != nil {
			return nil, err
		}
		c.cp, c.seq, c.state = cp, 0, copyStale
		log.Info().Int("drive", c.drive).Msg("Created the metadata store")
		return &candidate{copy: c, cp: cp}, nil
	}
	return nil, fmt.Errorf("%w: no drive that should hold one is writable", ErrNoMetadataCopy)
}

func (m *mirror) createEmpty(root string) (*metaCopy, error) {
	tmp, err := newCopyTemp(root)
	if err != nil {
		return nil, err
	}

	cp, err := openCopy(tmp, m.cacheBytes)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create metadata store %s: %w", tmp, err), os.RemoveAll(tmp))
	}

	b := cp.db.NewBatch()
	err = errors.Join(b.Set(mirrorSetKey, []byte(m.drives.SetID()), nil), b.Set(mirrorSeqKey, encodeSeq(0), nil))
	if err == nil {
		err = b.Commit(pebble.Sync)
	}
	err = errors.Join(err, b.Close(), cp.close())
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialise metadata store %s: %w", tmp, err), os.RemoveAll(tmp))
	}

	if err := installDir(tmp, copyDir(root)); err != nil {
		return nil, err
	}
	return openCopy(copyDir(root), m.cacheBytes)
}

// levelCopies rebuilds from the source every reachable copy that is behind it or untrusted.
func (m *mirror) levelCopies(ctx context.Context, state mirrorState, source *candidate) error {
	var live []*mirrorCopy
	for _, c := range m.copies {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !m.drives.DriveWritable(c.drive) {
			continue
		}

		upToDate := source.copy != nil && c.seq == source.seq && state.isCurrent(m.drives.DriveID(c.drive))
		if c.cp != nil && (c == source.copy || upToDate) {
			c.state = copyLive
			live = append(live, c)
			continue
		}

		if err := m.rebuildOffline(source.cp, c); err != nil {
			c.state = copyStale
			c.lastErr = err.Error()
			m.drives.ReportDriveError(c.drive, err)
			log.Error().Err(err).Int("drive", c.drive).Msg("Could not rebuild a metadata copy; running with one copy less")
			continue
		}
		if c.seq != source.seq {
			return fmt.Errorf("metadata copy on drive %d holds sequence %d after its rebuild, the source holds %d", c.drive, c.seq, source.seq)
		}
		c.state, c.unreadable, c.lastErr = copyLive, false, ""
		live = append(live, c)
	}

	if len(live) == 0 {
		return fmt.Errorf("%w: no copy could be opened or rebuilt", ErrNoMetadataCopy)
	}
	m.live = live
	return nil
}

func (m *mirror) rebuildOffline(src *metaCopy, c *mirrorCopy) error {
	if c.cp != nil {
		if err := c.cp.close(); err != nil {
			log.Warn().Err(err).Int("drive", c.drive).Msg("Outdated metadata copy did not close cleanly before its rebuild")
		}
		c.cp = nil
	}

	cp, err := installCheckpoint(src, m.drives.DriveRoot(c.drive), m.cacheBytes)
	if err != nil {
		return err
	}

	seq, err := readSeq(cp.db)
	if err != nil {
		return errors.Join(err, cp.close())
	}
	c.cp, c.seq = cp, seq
	log.Info().Int("drive", c.drive).Uint64("sequence", seq).Msg("Metadata copy rebuilt")
	return nil
}

// newCopyTemp never creates the drive root: a wiped or unmounted drive must not get a copy on
// the disk underneath it.
func newCopyTemp(root string) (string, error) {
	sys := filepath.Join(root, systemDirName)
	if err := os.Mkdir(sys, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("create %s: %w", sys, err)
	}
	return filepath.Join(sys, copyTempPrefix+strconv.FormatInt(time.Now().UnixNano(), 36)), nil
}

// installCheckpoint writes a checkpoint of src next to the copy on root and swaps it in place of
// the copy, so a crash leaves either the old copy or the complete new one.
func installCheckpoint(src *metaCopy, root string, cacheBytes int64) (*metaCopy, error) {
	tmp, err := newCopyTemp(root)
	if err != nil {
		return nil, err
	}

	slot, err := src.gate.enter("checkpoint")
	if err != nil {
		return nil, err
	}
	err = src.db.Checkpoint(tmp, pebble.WithFlushedWAL())
	src.gate.leave(slot)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("checkpoint metadata into %s: %w", tmp, err), os.RemoveAll(tmp))
	}

	if err := installDir(tmp, copyDir(root)); err != nil {
		return nil, err
	}

	cp, err := openCopy(copyDir(root), cacheBytes)
	if err != nil {
		return nil, fmt.Errorf("open rebuilt metadata copy %s: %w", copyDir(root), err)
	}
	return cp, nil
}

func installDir(tmp, dir string) error {
	parent := filepath.Dir(dir)
	old := ""
	if dirExists(dir) {
		old = filepath.Join(parent, copyOldPrefix+strconv.FormatInt(time.Now().UnixNano(), 36))
		if err := os.Rename(dir, old); err != nil {
			return errors.Join(fmt.Errorf("set aside %s: %w", dir, err), os.RemoveAll(tmp))
		}
	}

	if err := os.Rename(tmp, dir); err != nil {
		return errors.Join(fmt.Errorf("install %s: %w", dir, err), os.RemoveAll(tmp))
	}
	if err := syncDir(parent); err != nil {
		return err
	}

	if old != "" {
		if err := os.RemoveAll(old); err != nil {
			log.Warn().Err(err).Str("path", old).Msg("Could not remove a replaced metadata copy")
		}
	}
	return nil
}

func removeLeftovers(root string) error {
	sys := filepath.Join(root, systemDirName)
	entries, err := os.ReadDir(sys)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list %s: %w", sys, err)
	}

	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, copyTempPrefix) && !strings.HasPrefix(name, copyOldPrefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(sys, name)); err != nil {
			return fmt.Errorf("remove interrupted metadata rebuild %s: %w", name, err)
		}
	}
	return nil
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func sortByDrive(copies []*mirrorCopy) []*mirrorCopy {
	out := slices.Clone(copies)
	slices.SortFunc(out, func(a, b *mirrorCopy) int { return a.drive - b.drive })
	return out
}
