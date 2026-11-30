package driveset

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/phuslu/log"
)

var (
	ErrForeignDrive    = errors.New("drive belongs to another drive set")
	ErrStaleDrive      = errors.New("drive was replaced in this drive set")
	ErrUnformatted     = errors.New("drive is not empty and carries no drive set format")
	ErrGeometryChange  = errors.New("drive set geometry cannot change")
	ErrTooFewDrives    = errors.New("too few drives available")
	ErrUnknownDrive    = errors.New("path is not a drive of the drive set")
	ErrDriveNotMissing = errors.New("drive is not missing")
	ErrNotMounted      = errors.New("drive is not on a disk of its own")
)

var (
	lookupDevice = deviceOf
	storeFormat  = writeFormat
)

type State int32

const (
	StateOnline State = iota
	StateOffline
	StateHealing
	StateMissing
)

func (s State) String() string {
	switch s {
	case StateOnline:
		return "online"
	case StateOffline:
		return "offline"
	case StateHealing:
		return "healing"
	case StateMissing:
		return "missing"
	default:
		return "unknown"
	}
}

const (
	offlineAfterErrors = 3
	ProbeInterval      = 30 * time.Second
)

type Drive struct {
	Index int

	mu      sync.Mutex
	id      string
	path    atomic.Pointer[string]
	state   atomic.Int32
	errors  atomic.Int32
	lastErr atomic.Pointer[string]

	// unbound is set on a drive that was unreachable at startup: its path was only a guess among
	// the unreachable paths, so another missing member may turn up there.
	unbound bool
}

func newDrive(index int, path, id string) *Drive {
	d := &Drive{Index: index, id: id}
	d.path.Store(&path)
	return d
}

// Path is the directory of the drive. It changes only while the drive is offline, when a drive
// unreachable at startup turns up at the path another missing member was given.
func (d *Drive) Path() string {
	return *d.path.Load()
}

func (d *Drive) ID() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.id
}

func (d *Drive) State() State {
	return State(d.state.Load())
}

// Writable reports whether new shards may land on the drive. A healing drive takes writes so
// it does not fall further behind while it is refilled.
func (d *Drive) Writable() bool {
	state := d.State()
	return state == StateOnline || state == StateHealing
}

func (d *Drive) LastError() string {
	if msg := d.lastErr.Load(); msg != nil {
		return *msg
	}
	return ""
}

func (d *Drive) setState(s State) {
	d.state.Store(int32(s))
}

// ReportSuccess clears the error streak of a drive after an I/O that worked.
func (d *Drive) ReportSuccess() {
	if d.errors.Load() != 0 {
		d.errors.Store(0)
	}
}

// ReportError records a failed I/O. The drive goes offline at once when its root is gone or the
// device reports an I/O error, and after a few consecutive failures otherwise.
func (d *Drive) ReportError(err error) {
	if err == nil || !d.Writable() {
		return
	}

	msg := err.Error()
	d.lastErr.Store(&msg)

	if isDeviceError(err) || !d.RootPresent() || d.errors.Add(1) >= offlineAfterErrors {
		d.setState(StateOffline)
		log.Warn().Err(err).Int("drive", d.Index).Str("path", d.Path()).Msg("Drive marked offline")
	}
}

// RootPresent reports whether the drive still carries its format, which tells a wiped or
// unmounted drive apart from a file that is simply absent.
func (d *Drive) RootPresent() bool {
	_, err := os.Stat(formatPath(d.Path()))
	return err == nil
}

func isDeviceError(err error) bool {
	return errors.Is(err, syscall.EIO) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.ENXIO) || errors.Is(err, syscall.ENODEV)
}

type Set struct {
	ID     string
	Data   int
	Parity int

	mu         sync.Mutex
	generation uint64
	members    []string
	refilling  []string
	drives     []*Drive

	onReplace []func(index int)
}

func (s *Set) Total() int {
	return s.Data + s.Parity
}

// Drives returns the drives ordered by index.
func (s *Set) Drives() []*Drive {
	return s.drives
}

// Paths lists the drive paths by format index, whatever order the configuration gave them in.
func (s *Set) Paths() []string {
	paths := make([]string, 0, len(s.drives))
	for _, d := range s.drives {
		paths = append(paths, d.Path())
	}
	return paths
}

func (s *Set) Drive(index int) *Drive {
	return s.drives[index]
}

// OnReplace registers a callback run after Replace put an empty drive in place of a missing
// member, or when such a drive comes back before its refill ended, so the caller can refill it.
func (s *Set) OnReplace(fn func(index int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onReplace = append(s.onReplace, fn)
}

func notifyReplaced(callbacks []func(int), index int) {
	for _, fn := range callbacks {
		fn(index)
	}
}

func (s *Set) WritableCount() int {
	n := 0
	for _, d := range s.drives {
		if d.Writable() {
			n++
		}
	}
	return n
}

// MarkHealed returns a refilled replacement drive to the online state and records on the drives
// that it no longer waits for a refill.
func (s *Set) MarkHealed(index int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d := s.drives[index]
	if d.State() != StateHealing {
		return
	}

	s.refilling = slices.DeleteFunc(s.refilling, func(id string) bool { return id == d.ID() })
	s.generation++
	d.setState(StateOnline)
	if err := s.publishFormats(); err != nil {
		log.Warn().Err(err).Int("drive", index).Msg("Could not record the end of a refill on every drive")
	}
	log.Info().Int("drive", index).Str("path", d.Path()).Msg("Replacement drive refilled")
}

func (s *Set) awaitsRefill(id string) bool {
	return slices.Contains(s.refilling, id)
}

// Open recognises the drives listed in paths. On first use every drive must be empty and gets a
// fresh format; afterwards each drive is matched to its index by its own format, and any other
// mismatch is refused. An empty directory where a member is missing stays missing until Replace.
func Open(paths []string, parity int) (*Set, error) {
	if len(paths) < 2 || parity < 1 || parity >= len(paths) {
		return nil, fmt.Errorf("%w: %d drives with %d parity", ErrGeometryChange, len(paths), parity)
	}

	found := make([]inspection, len(paths))
	formatted := 0
	for i, p := range paths {
		found[i] = inspect(p)
		if found[i].kind == kindFormatted {
			formatted++
		}
	}

	if formatted == 0 {
		return create(paths, parity, found)
	}
	return reopen(paths, parity, found)
}

func create(paths []string, parity int, found []inspection) (*Set, error) {
	for _, f := range found {
		switch f.kind {
		case kindForeignData:
			return nil, fmt.Errorf("%w: %v", ErrUnformatted, f.err)
		case kindUnavailable:
			if !errors.Is(f.err, fs.ErrNotExist) {
				return nil, fmt.Errorf("drive %s: %w", f.path, f.err)
			}
			if err := os.MkdirAll(f.path, 0o755); err != nil {
				return nil, fmt.Errorf("create drive %s: %w", f.path, err)
			}
		}
	}

	for i, p := range paths {
		if err := checkMounted(p, slices.Delete(slices.Clone(paths), i, i+1)); err != nil {
			return nil, err
		}
	}

	setID, err := newID()
	if err != nil {
		return nil, err
	}

	s := &Set{ID: setID, Data: len(paths) - parity, Parity: parity, generation: 1, members: make([]string, len(paths))}
	for i := range paths {
		if s.members[i], err = newID(); err != nil {
			return nil, err
		}
		d := newDrive(i, paths[i], s.members[i])
		s.drives = append(s.drives, d)
	}

	for _, d := range s.drives {
		if err := writeFormat(d.Path(), s.formatFor(d.Index)); err != nil {
			return nil, fmt.Errorf("format drive %s: %w", d.Path(), err)
		}
	}

	log.Info().Str("set", s.ID).Int("drives", len(paths)).Int("data", s.Data).Int("parity", s.Parity).Msg("Formatted a new drive set")
	return s, nil
}

func reference(found []inspection) Format {
	var ref Format
	for _, f := range found {
		if f.kind == kindFormatted && f.format.Generation >= ref.Generation {
			ref = f.format
		}
	}
	return ref
}

func reopen(paths []string, parity int, found []inspection) (*Set, error) {
	ref := reference(found)

	if len(paths) != ref.total() {
		return nil, fmt.Errorf("%w: the drive set on these drives has %d drives, the configuration lists %d (adding or removing drives is not supported)", ErrGeometryChange, ref.total(), len(paths))
	}
	if parity != ref.Parity {
		return nil, fmt.Errorf("%w: the drive set was created with parity %d, the configuration asks for %d", ErrGeometryChange, ref.Parity, parity)
	}

	s := &Set{ID: ref.SetID, Data: ref.Data, Parity: ref.Parity, generation: ref.Generation, members: slices.Clone(ref.Drives), refilling: slices.Clone(ref.Refilling), drives: make([]*Drive, len(paths))}

	var spare []inspection
	for _, f := range found {
		if f.kind != kindFormatted {
			spare = append(spare, f)
			continue
		}

		if err := s.admit(f); err != nil {
			return nil, err
		}
	}

	online := 0
	for _, d := range s.drives {
		if d != nil {
			online++
		}
	}
	if online < s.Data {
		return nil, fmt.Errorf("%w: %d of %d drives carry this drive set, %d are needed to read the data", ErrTooFewDrives, online, len(paths), s.Data)
	}

	if err := s.fillMissing(spare); err != nil {
		return nil, err
	}

	for _, f := range found {
		if f.kind == kindFormatted && f.format.Generation < s.generation {
			if err := writeFormat(f.path, s.formatFor(f.format.Index)); err != nil {
				return nil, fmt.Errorf("refresh format of %s: %w", f.path, err)
			}
		}
	}

	return s, nil
}

func (s *Set) admit(f inspection) error {
	format := f.format
	switch {
	case format.SetID != s.ID:
		return fmt.Errorf("%w: %s carries set %s, the other drives carry set %s", ErrForeignDrive, f.path, format.SetID, s.ID)
	case format.Data != s.Data || format.Parity != s.Parity:
		return fmt.Errorf("%w: %s was formatted for %d+%d shards, the set uses %d+%d", ErrGeometryChange, f.path, format.Data, format.Parity, s.Data, s.Parity)
	case s.members[format.Index] != format.DriveID:
		return fmt.Errorf("%w: %s was drive %d before it was replaced; wipe it to reuse it", ErrStaleDrive, f.path, format.Index)
	case s.drives[format.Index] != nil:
		return fmt.Errorf("%w: %s and %s both claim drive %d", ErrForeignDrive, s.drives[format.Index].Path(), f.path, format.Index)
	}

	d := newDrive(format.Index, f.path, format.DriveID)
	if s.awaitsRefill(format.DriveID) {
		d.setState(StateHealing)
	}
	s.drives[format.Index] = d
	return nil
}

func (s *Set) fillMissing(spare []inspection) error {
	next := 0

	for index, d := range s.drives {
		if d != nil {
			continue
		}

		spot := spare[next]
		next++

		drive := newDrive(index, spot.path, s.members[index])
		s.drives[index] = drive

		switch spot.kind {
		case kindForeignData:
			return fmt.Errorf("%w: %v", ErrUnformatted, spot.err)
		case kindUnavailable:
			drive.unbound = true
			drive.setState(StateOffline)
			msg := spot.err.Error()
			drive.lastErr.Store(&msg)
			log.Warn().Err(spot.err).Int("drive", index).Str("path", spot.path).Msg("Drive unavailable at startup, running degraded")
		case kindEmpty:
			drive.markMissing()
		}
	}
	return nil
}

func (d *Drive) markMissing() {
	if d.State() == StateMissing {
		return
	}
	d.setState(StateMissing)
	msg := "empty directory in place of a missing drive: run `hangar storage drive replace " + d.Path() + "` to rebuild it there"
	d.lastErr.Store(&msg)
	log.Warn().Int("drive", d.Index).Str("path", d.Path()).Msg("Empty directory where a drive is missing; it is used only after `hangar storage drive replace`")
}

func (s *Set) claim(d *Drive) error {
	id, err := newID()
	if err != nil {
		return err
	}

	d.mu.Lock()
	d.id = id
	d.mu.Unlock()

	s.refilling = slices.DeleteFunc(s.refilling, func(old string) bool { return old == s.members[d.Index] })
	s.refilling = append(s.refilling, id)
	s.members[d.Index] = id
	s.generation++
	d.setState(StateHealing)

	log.Warn().Int("drive", d.Index).Str("path", d.Path()).Msg("Empty drive takes the place of a missing member and will be refilled")
	return nil
}

// Replace formats the empty directory at path as the new member for its missing drive and starts
// its refill. It is the only way an empty directory joins an existing drive set.
func (s *Set) Replace(path string) (int, error) {
	s.mu.Lock()

	var d *Drive
	for _, candidate := range s.drives {
		if candidate.Path() == path {
			d = candidate
		}
	}
	if d == nil {
		s.mu.Unlock()
		return 0, fmt.Errorf("%w: %s", ErrUnknownDrive, path)
	}
	if d.Writable() {
		s.mu.Unlock()
		return 0, fmt.Errorf("%w: drive %d at %s is %s", ErrDriveNotMissing, d.Index, path, d.State())
	}

	found := inspect(path)
	switch found.kind {
	case kindFormatted:
		s.mu.Unlock()
		if found.format.SetID == s.ID && found.format.DriveID == s.members[d.Index] {
			return 0, fmt.Errorf("%w: %s still carries drive %d; it comes back online by itself", ErrDriveNotMissing, path, d.Index)
		}
		return 0, fmt.Errorf("%w: %s carries a drive set format; wipe it to use it as a replacement", ErrForeignDrive, path)
	case kindForeignData:
		s.mu.Unlock()
		return 0, fmt.Errorf("%w: %v", ErrUnformatted, found.err)
	case kindUnavailable:
		s.mu.Unlock()
		return 0, fmt.Errorf("replace drive %d at %s: %w", d.Index, path, found.err)
	}

	var others []string
	for _, other := range s.drives {
		if other != d && other.Writable() {
			others = append(others, other.Path())
		}
	}
	if err := checkMounted(path, others); err != nil {
		s.mu.Unlock()
		return 0, err
	}

	before := s.snapshot(d)
	if err := s.claim(d); err != nil {
		s.mu.Unlock()
		return 0, err
	}

	if err := storeFormat(path, s.formatFor(d.Index)); err != nil {
		s.restore(d, before)
		err = fmt.Errorf("format replacement drive %d at %s: %w", d.Index, path, err)
		if cleanErr := os.RemoveAll(filepath.Join(path, SystemDirName)); cleanErr != nil {
			err = errors.Join(err, fmt.Errorf("remove partial format of %s: %w", path, cleanErr))
		}
		s.mu.Unlock()
		return 0, err
	}

	// The replacement carries the new membership from here on, so it is never undone: a drive
	// that missed it gets it when the set is next opened.
	if err := s.publishFormats(); err != nil {
		log.Warn().Err(err).Int("drive", d.Index).Msg("Replacement recorded, but not on every drive yet")
	}
	d.errors.Store(0)
	d.lastErr.Store(nil)
	onReplace := slices.Clone(s.onReplace)
	s.mu.Unlock()

	notifyReplaced(onReplace, d.Index)
	return d.Index, nil
}

type membership struct {
	id         string
	members    []string
	refilling  []string
	generation uint64
	state      State
}

func (s *Set) snapshot(d *Drive) membership {
	return membership{id: d.ID(), members: slices.Clone(s.members), refilling: slices.Clone(s.refilling), generation: s.generation, state: d.State()}
}

func (s *Set) restore(d *Drive, m membership) {
	d.mu.Lock()
	d.id = m.id
	d.mu.Unlock()

	s.members = m.members
	s.refilling = m.refilling
	s.generation = m.generation
	d.setState(m.state)
}

func (s *Set) publishFormats() error {
	var errs []error
	for _, d := range s.drives {
		if !d.Writable() {
			continue
		}
		if err := storeFormat(d.Path(), s.formatFor(d.Index)); err != nil {
			errs = append(errs, fmt.Errorf("write format of drive %d (%s): %w", d.Index, d.Path(), err))
		}
	}
	return errors.Join(errs...)
}

func (s *Set) formatFor(index int) Format {
	return Format{
		Version:    formatVersion,
		SetID:      s.ID,
		DriveID:    s.members[index],
		Index:      index,
		Data:       s.Data,
		Parity:     s.Parity,
		Drives:     slices.Clone(s.members),
		Generation: s.generation,
		Refilling:  slices.Clone(s.refilling),
	}
}

// Probe checks every drive once: a drive that lost its format goes offline, an offline drive
// that answers with its own format comes back online, and an empty directory in its place is
// reported missing. It returns the indexes that came back.
func (s *Set) Probe() []int {
	var changed []int
	for _, d := range s.drives {
		if d.Writable() && d.RootPresent() {
			continue
		}
		if d.Writable() {
			d.ReportError(fmt.Errorf("drive %s: %w", d.Path(), fs.ErrNotExist))
		}
		changed = append(changed, s.probe(d)...)
	}
	return changed
}

func (s *Set) probe(d *Drive) []int {
	s.mu.Lock()
	found := inspect(d.Path())

	switch found.kind {
	case kindFormatted:
		f := found.format
		if owner := s.unboundOwner(d, f); owner != nil {
			s.swapPaths(d, owner)
			log.Info().Int("drive", owner.Index).Str("path", owner.Path()).Msg("Drive found at the path guessed for another drive unreachable at startup")
			back := s.bringBack(owner, f)
			return append(back, s.probe(d)...)
		}
		if f.SetID != s.ID || f.Index != d.Index || f.DriveID != s.members[d.Index] {
			s.mu.Unlock()
			log.Warn().Int("drive", d.Index).Str("path", d.Path()).Msg("Drive answered with another identity and stays offline")
			return nil
		}
		return s.bringBack(d, f)

	case kindEmpty:
		d.markMissing()
		s.mu.Unlock()
		return nil

	default:
		s.mu.Unlock()
		return nil
	}
}

// unboundOwner returns the member a format found at d's path belongs to when both drives were
// unreachable at startup: their paths were assigned in configuration order, not by identity.
func (s *Set) unboundOwner(d *Drive, f Format) *Drive {
	if !d.unbound || f.SetID != s.ID || f.Index == d.Index || f.Index < 0 || f.Index >= len(s.drives) {
		return nil
	}

	owner := s.drives[f.Index]
	if !owner.unbound || owner.Writable() || f.DriveID != s.members[f.Index] {
		return nil
	}
	return owner
}

func (s *Set) swapPaths(a, b *Drive) {
	pathA, pathB := a.Path(), b.Path()
	a.path.Store(&pathB)
	b.path.Store(&pathA)
}

// bringBack returns a drive that answered with its own format to service; it is called with s.mu
// held and releases it.
func (s *Set) bringBack(d *Drive, f Format) []int {
	d.errors.Store(0)
	d.unbound = false
	refill := s.awaitsRefill(f.DriveID)
	onReplace := slices.Clone(s.onReplace)

	if !refill {
		d.setState(StateOnline)
		s.mu.Unlock()
		log.Info().Int("drive", d.Index).Str("path", d.Path()).Msg("Drive back online")
		return []int{d.Index}
	}

	d.setState(StateHealing)
	s.mu.Unlock()
	log.Info().Int("drive", d.Index).Str("path", d.Path()).Msg("Replacement drive back, its refill resumes")
	notifyReplaced(onReplace, d.Index)
	return []int{d.Index}
}

// Run probes offline drives until ctx ends.
func (s *Set) Run(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	ticker := time.NewTicker(ProbeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Probe()
		}
	}
}

// ReplacementsPending lists drives that still wait for a refill.
func (s *Set) ReplacementsPending() []int {
	var out []int
	for _, d := range s.drives {
		if d.State() == StateHealing {
			out = append(out, d.Index)
		}
	}
	return out
}

// checkMounted refuses a drive that shares the filesystem of its parent directory or of / while
// every other drive sits on a disk of its own: that is the empty mount point of a disk that did not
// mount, and filling it would fill the system disk.
func checkMounted(path string, others []string) error {
	root, ok := lookupDevice("/")
	if !ok {
		return nil
	}

	own := map[uint64]bool{}
	for _, other := range others {
		dev, ok := lookupDevice(other)
		if !ok {
			continue
		}
		parent, ok := lookupDevice(filepath.Dir(other))
		if !ok || dev == parent || dev == root || own[dev] {
			return nil
		}
		own[dev] = true
	}
	if len(own) == 0 {
		return nil
	}

	dev, ok := lookupDevice(path)
	if !ok {
		return nil
	}
	parent, parentOK := lookupDevice(filepath.Dir(path))
	if dev == root || parentOK && dev == parent {
		return fmt.Errorf("%w: %s is on the same filesystem as its parent directory while the other drives each have their own disk; mount the disk there first", ErrNotMounted, path)
	}
	return nil
}
