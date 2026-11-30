package driveset

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/phuslu/log"
)

var (
	ErrForeignDrive   = errors.New("drive belongs to another drive set")
	ErrStaleDrive     = errors.New("drive was replaced in this drive set")
	ErrUnformatted    = errors.New("drive is not empty and carries no drive set format")
	ErrGeometryChange = errors.New("drive set geometry cannot change")
	ErrTooFewDrives   = errors.New("too few drives available")
)

type State int32

const (
	StateOnline State = iota
	StateOffline
	StateHealing
)

func (s State) String() string {
	switch s {
	case StateOnline:
		return "online"
	case StateOffline:
		return "offline"
	case StateHealing:
		return "healing"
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
	Path  string

	mu      sync.Mutex
	id      string
	state   atomic.Int32
	errors  atomic.Int32
	lastErr atomic.Pointer[string]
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
	return d.State() != StateOffline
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
	if err == nil || d.State() == StateOffline {
		return
	}

	msg := err.Error()
	d.lastErr.Store(&msg)

	if isDeviceError(err) || !d.RootPresent() || d.errors.Add(1) >= offlineAfterErrors {
		d.setState(StateOffline)
		log.Warn().Err(err).Int("drive", d.Index).Str("path", d.Path).Msg("Drive marked offline")
	}
}

// RootPresent reports whether the drive still carries its format, which tells a wiped or
// unmounted drive apart from a file that is simply absent.
func (d *Drive) RootPresent() bool {
	_, err := os.Stat(formatPath(d.Path))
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
	drives     []*Drive

	onReplace func(index int)
}

func (s *Set) Total() int {
	return s.Data + s.Parity
}

// Drives returns the drives ordered by index.
func (s *Set) Drives() []*Drive {
	return s.drives
}

func (s *Set) Drive(index int) *Drive {
	return s.drives[index]
}

// OnReplace registers the callback run after an empty drive took the place of a missing member,
// so the caller can refill it.
func (s *Set) OnReplace(fn func(index int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onReplace = fn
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

// MarkHealed returns a refilled replacement drive to the online state.
func (s *Set) MarkHealed(index int) {
	d := s.drives[index]
	if d.State() == StateHealing {
		d.setState(StateOnline)
		log.Info().Int("drive", index).Str("path", d.Path).Msg("Replacement drive refilled")
	}
}

// Open recognises the drives listed in paths. On first use every drive must be empty and gets a
// fresh format; afterwards each drive is matched to its index by its own format, an empty drive
// takes the place of a missing member, and any other mismatch is refused.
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

	setID, err := newID()
	if err != nil {
		return nil, err
	}

	s := &Set{ID: setID, Data: len(paths) - parity, Parity: parity, generation: 1, members: make([]string, len(paths))}
	for i := range paths {
		if s.members[i], err = newID(); err != nil {
			return nil, err
		}
		d := &Drive{Index: i, Path: paths[i], id: s.members[i]}
		s.drives = append(s.drives, d)
	}

	for _, d := range s.drives {
		if err := writeFormat(d.Path, s.formatFor(d.Index)); err != nil {
			return nil, fmt.Errorf("format drive %s: %w", d.Path, err)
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

	s := &Set{ID: ref.SetID, Data: ref.Data, Parity: ref.Parity, generation: ref.Generation, members: slices.Clone(ref.Drives), drives: make([]*Drive, len(paths))}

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

	replaced, err := s.fillMissing(spare)
	if err != nil {
		return nil, err
	}
	if replaced {
		if err := s.publishFormats(); err != nil {
			return nil, err
		}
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
		return fmt.Errorf("%w: %s and %s both claim drive %d", ErrForeignDrive, s.drives[format.Index].Path, f.path, format.Index)
	}

	s.drives[format.Index] = &Drive{Index: format.Index, Path: f.path, id: format.DriveID}
	return nil
}

func (s *Set) fillMissing(spare []inspection) (bool, error) {
	replaced := false
	next := 0

	for index, d := range s.drives {
		if d != nil {
			continue
		}

		spot := spare[next]
		next++

		drive := &Drive{Index: index, Path: spot.path, id: s.members[index]}
		s.drives[index] = drive

		switch spot.kind {
		case kindForeignData:
			return false, fmt.Errorf("%w: %v", ErrUnformatted, spot.err)
		case kindUnavailable:
			drive.setState(StateOffline)
			msg := spot.err.Error()
			drive.lastErr.Store(&msg)
			log.Warn().Err(spot.err).Int("drive", index).Str("path", spot.path).Msg("Drive unavailable at startup, running degraded")
		case kindEmpty:
			if err := s.claim(drive); err != nil {
				return false, err
			}
			replaced = true
		}
	}
	return replaced, nil
}

func (s *Set) claim(d *Drive) error {
	id, err := newID()
	if err != nil {
		return err
	}

	d.mu.Lock()
	d.id = id
	d.mu.Unlock()

	s.members[d.Index] = id
	s.generation++
	d.setState(StateHealing)

	log.Warn().Int("drive", d.Index).Str("path", d.Path).Msg("Empty drive takes the place of a missing member and will be refilled")
	return nil
}

func (s *Set) publishFormats() error {
	var errs []error
	for _, d := range s.drives {
		if !d.Writable() {
			continue
		}
		if err := writeFormat(d.Path, s.formatFor(d.Index)); err != nil {
			errs = append(errs, fmt.Errorf("write format of drive %d (%s): %w", d.Index, d.Path, err))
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
	}
}

// Probe checks every drive once: a drive that lost its format goes offline, an offline drive
// that answers with its own format comes back online and an empty one becomes a replacement. It
// returns the indexes that came back.
func (s *Set) Probe() []int {
	var changed []int
	for _, d := range s.drives {
		if d.State() != StateOffline && d.RootPresent() {
			continue
		}
		if d.State() != StateOffline {
			d.ReportError(fmt.Errorf("drive %s: %w", d.Path, fs.ErrNotExist))
		}
		if s.probe(d) {
			changed = append(changed, d.Index)
		}
	}
	return changed
}

func (s *Set) probe(d *Drive) bool {
	s.mu.Lock()
	found := inspect(d.Path)

	switch found.kind {
	case kindFormatted:
		f := found.format
		if f.SetID != s.ID || f.Index != d.Index || f.DriveID != s.members[d.Index] {
			s.mu.Unlock()
			log.Warn().Int("drive", d.Index).Str("path", d.Path).Msg("Drive answered with another identity and stays offline")
			return false
		}
		d.errors.Store(0)
		d.setState(StateOnline)
		s.mu.Unlock()
		log.Info().Int("drive", d.Index).Str("path", d.Path).Msg("Drive back online")
		return true

	case kindEmpty:
		if err := s.claim(d); err != nil {
			s.mu.Unlock()
			log.Error().Err(err).Int("drive", d.Index).Msg("Failed to claim replacement drive")
			return false
		}
		if err := s.publishFormats(); err != nil {
			d.setState(StateOffline)
			s.mu.Unlock()
			log.Error().Err(err).Int("drive", d.Index).Msg("Failed to format replacement drive")
			return false
		}
		d.errors.Store(0)
		onReplace := s.onReplace
		s.mu.Unlock()

		if onReplace != nil {
			onReplace(d.Index)
		}
		return true

	default:
		s.mu.Unlock()
		return false
	}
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
