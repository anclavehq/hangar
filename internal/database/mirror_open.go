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

const migratedStoreLayout = "20060102-150405"

type candidate struct {
	copy *mirrorCopy
	cp   *metaCopy
	seq  uint64
}

// reconcile opens every reachable copy and brings each one level with the most recent copy that
// the mirror state still trusts. A single-directory store found next to no copy is migrated.
func (m *mirror) reconcile(ctx context.Context, legacyPath string) error {
	state := newestState(m.drives)
	m.stateGen = state.Generation

	if err := m.openCopies(); err != nil {
		return err
	}

	legacy, err := m.openLegacy(legacyPath)
	if err != nil {
		return err
	}
	if legacy != nil {
		defer func() {
			if legacy.cp != nil {
				_ = legacy.cp.close() // only reached on a failed start, which reports its own error
			}
		}()
	}

	source, err := m.chooseSource(state, legacy)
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

	if legacy != nil {
		if err := m.retireLegacy(legacyPath, legacy); err != nil {
			return err
		}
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
	cp, err := openCopy(dir, m.memory)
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

func (m *mirror) openLegacy(path string) (*candidate, error) {
	if path == "" || !dirExists(path) {
		return nil, nil
	}

	cp, err := openCopy(path, m.memory)
	if err != nil {
		return nil, fmt.Errorf("open metadata store %s: %w", path, err)
	}
	legacy := &candidate{cp: cp}

	setID, err := readSetID(cp.db)
	if err == nil {
		legacy.seq, err = readSeq(cp.db)
	}
	if err == nil {
		err = m.checkLegacy(path, setID)
	}
	if err == nil && setID == "" {
		err = m.stampLegacy(legacy)
	}
	if err != nil {
		return nil, errors.Join(err, cp.close())
	}
	return legacy, nil
}

func (m *mirror) checkLegacy(path, setID string) error {
	if setID != "" && setID != m.drives.SetID() {
		return fmt.Errorf("%w: %s was migrated to drive set %q, the drives carry set %q", ErrMetadataConflict, path, setID, m.drives.SetID())
	}
	if setID != "" {
		return nil
	}

	for _, c := range m.copies {
		if c.cp != nil {
			return fmt.Errorf("%w: %s holds a database and %s holds a metadata copy; move one of them away", ErrMetadataConflict, path, copyDir(m.drives.DriveRoot(c.drive)))
		}
	}
	if m.stateGen > 0 {
		return fmt.Errorf("%w: %s holds a database but the drives already carry a metadata mirror; move it away", ErrMetadataConflict, path)
	}
	return nil
}

func (m *mirror) stampLegacy(legacy *candidate) error {
	b := legacy.cp.db.NewBatch()
	defer b.Close()

	if err := b.Set(mirrorSetKey, []byte(m.drives.SetID()), nil); err != nil {
		return fmt.Errorf("stamp metadata store: %w", err)
	}
	if err := b.Set(mirrorSeqKey, encodeSeq(legacy.seq), nil); err != nil {
		return fmt.Errorf("stamp metadata store: %w", err)
	}
	if err := b.Commit(pebble.Sync); err != nil {
		return fmt.Errorf("stamp metadata store: %w", err)
	}
	return nil
}

// chooseSource picks the trusted copy with the highest sequence; a legacy store only wins over
// copies that are behind it.
func (m *mirror) chooseSource(state mirrorState, legacy *candidate) (*candidate, error) {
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
	if legacy != nil && (best == nil || legacy.seq > best.seq) {
		best = legacy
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

	cp, err := openCopy(tmp, m.memory)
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
	return openCopy(copyDir(root), m.memory)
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

	cp, err := installCheckpoint(src, m.drives.DriveRoot(c.drive), m.memory)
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

func (m *mirror) retireLegacy(path string, legacy *candidate) error {
	for _, c := range m.live {
		if c.seq < legacy.seq {
			return fmt.Errorf("metadata copy on drive %d holds sequence %d, the migrated store holds %d", c.drive, c.seq, legacy.seq)
		}
	}

	if err := legacy.cp.close(); err != nil {
		return fmt.Errorf("close migrated metadata store %s: %w", path, err)
	}
	legacy.cp = nil

	target, err := freeName(path + ".migrated-" + m.now().UTC().Format(migratedStoreLayout))
	if err != nil {
		return err
	}
	if err := os.Rename(path, target); err != nil {
		return fmt.Errorf("set aside migrated metadata store %s: %w", path, err)
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return err
	}

	log.Warn().Str("from", path).Str("kept_as", target).Int("copies", len(m.live)).Msg("Metadata store moved onto the drives; the old store is kept and can be deleted once the server runs well")
	return nil
}

func freeName(base string) (string, error) {
	name := base
	for i := 1; ; i++ {
		_, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("stat %s: %w", name, err)
		}
		name = base + "." + strconv.Itoa(i)
	}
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
func installCheckpoint(src *metaCopy, root string, memory copyMemory) (*metaCopy, error) {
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

	cp, err := openCopy(copyDir(root), memory)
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

// NewestCopy returns the metadata copy among dirs holding the highest sequence, or "" when none
// exists. Copies with the same sequence hold the same data.
func NewestCopy(dirs []string) (string, error) {
	newest := ""
	var newestSeq uint64
	for _, dir := range dirs {
		if !dirExists(dir) {
			continue
		}

		cp, err := openCopy(dir, copyMemory{cacheBytes: minBlockCacheBytes, memTableBytes: minMemTableBytes})
		if err != nil {
			return "", fmt.Errorf("open metadata copy %s: %w", dir, err)
		}
		seq, err := readSeq(cp.db)
		if err = errors.Join(err, cp.close()); err != nil {
			return "", fmt.Errorf("read metadata copy %s: %w", dir, err)
		}

		if newest == "" || seq > newestSeq {
			newest, newestSeq = dir, seq
		}
	}
	return newest, nil
}
