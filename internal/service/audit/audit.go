package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/phuslu/log"
)

const (
	ActorTypeAdmin  = "admin"
	ActorTypeS3Key  = "s3key"
	ActorTypeCLI    = "cli"
	ActorTypeSystem = "system"

	ResultSuccess = "success"
	ResultError   = "error"
)

type Event struct {
	TS         int64  `json:"ts"`
	Actor      string `json:"actor,omitempty"`
	ActorType  string `json:"actor_type"`
	Action     string `json:"action"`
	TargetType string `json:"target_type,omitempty"`
	Target     string `json:"target,omitempty"`
	Result     string `json:"result"`
	Error      string `json:"error,omitempty"`
	IP         string `json:"ip,omitempty"`
	UserAgent  string `json:"user_agent,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	Extra      any    `json:"extra,omitempty"`
}

type Options struct {
	Enabled       bool
	Path          string
	MaxSizeBytes  int64
	MaxBackups    int
	RetentionDays int
}

const tailBlockSize = 64 * 1024

var (
	mu       sync.Mutex
	f        *os.File
	opts     Options
	curSize  int64
	writeSeq uint64
	nowFn    = func() time.Time { return time.Now() }

	syncMu    sync.Mutex
	syncedSeq uint64
)

var ErrDisabled = errors.New("audit log disabled")

func Init(o Options) error {
	mu.Lock()
	defer mu.Unlock()

	if f != nil {
		_ = f.Close()
		f = nil
		curSize = 0
	}

	opts = o
	if !o.Enabled {
		return nil
	}

	if o.Path == "" {
		return fmt.Errorf("audit: empty path")
	}
	if o.MaxSizeBytes <= 0 {
		opts.MaxSizeBytes = 100 * 1024 * 1024
	}

	if err := os.MkdirAll(filepath.Dir(o.Path), 0o755); err != nil {
		return fmt.Errorf("audit mkdir: %w", err)
	}

	if err := openLocked(); err != nil {
		return err
	}

	pruneBackups()
	pruneRetention()

	return nil
}

func Close() error {
	mu.Lock()
	defer mu.Unlock()

	opts.Enabled = false
	if f == nil {
		return nil
	}

	syncErr := f.Sync()
	closeErr := f.Close()
	f = nil
	curSize = 0
	return errors.Join(syncErr, closeErr)
}

func Enabled() bool {
	mu.Lock()
	defer mu.Unlock()
	return opts.Enabled
}

func Record(ev Event) {
	file, seq, err := appendEvent(ev)
	if err != nil {
		log.Error().Err(err).Str("action", ev.Action).Msg("audit: event not recorded")
		return
	}
	if file == nil {
		return
	}

	if err := syncThrough(file, seq); err != nil {
		log.Error().Err(err).Str("action", ev.Action).Msg("audit: event written but not synced")
	}
}

func appendEvent(ev Event) (*os.File, uint64, error) {
	mu.Lock()
	defer mu.Unlock()

	if !opts.Enabled {
		return nil, 0, nil
	}

	if ev.TS == 0 {
		ev.TS = nowFn().UnixMilli()
	}
	if ev.Result == "" {
		ev.Result = ResultSuccess
	}

	line, err := json.Marshal(ev)
	if err != nil {
		return nil, 0, fmt.Errorf("audit encode event: %w", err)
	}
	line = append(line, '\n')

	if f != nil && curSize+int64(len(line)) > opts.MaxSizeBytes {
		if err := rotateLocked(); err != nil {
			log.Error().Err(err).Str("path", opts.Path).Msg("audit: rotation failed")
		}
	}

	if f == nil {
		if err := openLocked(); err != nil {
			return nil, 0, err
		}
	}

	n, err := f.Write(line)
	curSize += int64(n)
	if err != nil {
		_ = f.Close()
		f = nil
		return nil, 0, fmt.Errorf("audit write %s: %w", opts.Path, err)
	}

	writeSeq++
	return f, writeSeq, nil
}

func syncThrough(file *os.File, seq uint64) error {
	syncMu.Lock()
	defer syncMu.Unlock()

	if syncedSeq >= seq {
		return nil
	}

	mu.Lock()
	target := writeSeq
	rotated := f != file
	mu.Unlock()

	if rotated {
		syncedSeq = max(syncedSeq, seq)
		return nil
	}

	if err := file.Sync(); err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("audit fsync %s: %w", file.Name(), err)
	}

	syncedSeq = target
	return nil
}

func openLocked() error {
	file, err := os.OpenFile(opts.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("audit open %s: %w", opts.Path, err)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("audit stat %s: %w", opts.Path, err)
	}

	f = file
	curSize = info.Size()
	return nil
}

func rotateLocked() error {
	old := f
	f = nil

	syncErr := old.Sync()
	closeErr := old.Close()
	if err := errors.Join(syncErr, closeErr); err != nil {
		return fmt.Errorf("audit close %s before rotation: %w", opts.Path, err)
	}

	rotated := fmt.Sprintf("%s.%d", opts.Path, nowFn().UnixNano())
	if err := os.Rename(opts.Path, rotated); err != nil {
		return fmt.Errorf("audit rotate %s: %w", opts.Path, err)
	}

	if err := openLocked(); err != nil {
		return err
	}

	pruneBackups()
	pruneRetention()

	return nil
}

func pruneBackups() {
	if opts.MaxBackups <= 0 {
		return
	}

	backups, err := listBackups()
	if err != nil {
		return
	}

	if len(backups) <= opts.MaxBackups {
		return
	}

	for _, b := range backups[opts.MaxBackups:] {
		_ = os.Remove(b)
	}
}

func pruneRetention() {
	if opts.RetentionDays <= 0 {
		return
	}

	cutoff := nowFn().AddDate(0, 0, -opts.RetentionDays)

	backups, err := listBackups()
	if err != nil {
		return
	}

	for _, b := range backups {
		info, err := os.Stat(b)
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(b)
		}
	}
}

func listBackups() ([]string, error) {
	dir := filepath.Dir(opts.Path)
	base := filepath.Base(opts.Path) + "."

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.HasPrefix(e.Name(), base) {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}

	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

func Tail(limit int) ([]Event, error) {
	mu.Lock()
	path := opts.Path
	enabled := opts.Enabled
	mu.Unlock()

	if !enabled {
		return nil, ErrDisabled
	}
	if limit <= 0 {
		limit = 100
	}

	lines, err := readLastLines(path, limit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Event{}, nil
		}
		return nil, err
	}

	out := make([]Event, 0, len(lines))
	for _, ln := range lines {
		if len(ln) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(ln, &ev); err != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

func readLastLines(path string, limit int) ([][]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("audit stat %s: %w", path, err)
	}

	offset := info.Size()
	var tail []byte
	newlines := 0

	for offset > 0 && newlines <= limit {
		n := min(int64(tailBlockSize), offset)
		offset -= n

		block := make([]byte, n, n+int64(len(tail)))
		if _, err := file.ReadAt(block, offset); err != nil {
			return nil, fmt.Errorf("audit read %s at %d: %w", path, offset, err)
		}

		newlines += bytes.Count(block, []byte{'\n'})
		tail = append(block, tail...)
	}

	lines := bytes.Split(bytes.TrimRight(tail, "\n"), []byte{'\n'})
	if offset > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}

	return lines, nil
}

func SetClockForTest(fn func() time.Time) {
	mu.Lock()
	defer mu.Unlock()
	if fn == nil {
		nowFn = func() time.Time { return time.Now() }
		return
	}
	nowFn = fn
}
