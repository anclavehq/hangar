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
	"github.com/anclavehq/hangar/internal/service/diskspace"
)

type dirSyncSet map[string]struct{}

func (d dirSyncSet) add(dir string) {
	d[dir] = struct{}{}
}

func (d dirSyncSet) sync() error {
	if len(d) == 0 || !config.SyncWrites() {
		return nil
	}

	if len(d) == 1 {
		for dir := range d {
			return syncChunkDir(dir)
		}
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(d))
	for dir := range d {
		wg.Add(1)
		go func(dir string) {
			defer wg.Done()
			errs <- syncChunkDir(dir)
		}(dir)
	}
	wg.Wait()
	close(errs)

	var all []error
	for err := range errs {
		if err != nil {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dir %s for sync: %w", dir, err)
	}

	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return fmt.Errorf("sync dir %s: %w", dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close dir %s: %w", dir, closeErr)
	}
	return nil
}

const chunkSyncParallelism = 4

var (
	syncChunkFile = (*os.File).Sync
	syncChunkDir  = syncDir
)

type chunkSink interface {
	open(id string) (io.ReadCloser, error)
	reuse(id string, payload []byte) error
	put(id string, payload []byte, release func()) error
	flush() error
}

func newChunkSink(store ChunkStore) chunkSink {
	switch s := store.(type) {
	case LocalChunkStore:
		return newLocalChunkSink()
	case *LocalECChunkStore:
		return newECChunkSink(s)
	default:
		return remoteChunkSink{store: store}
	}
}

type remoteChunkSink struct {
	store ChunkStore
}

// quorumChunkStore is a distributed store that can bring a chunk it already holds back to its
// write quorum, so deduplicating against an under-replicated chunk never acknowledges an object
// below quorum.
type quorumChunkStore interface {
	Reuse(hash string) error
}

func (s remoteChunkSink) open(id string) (io.ReadCloser, error) {
	exists, err := s.store.Exists(id)
	if err != nil {
		return nil, fmt.Errorf("check chunk %s: %w", id, err)
	}
	if !exists {
		return nil, ErrChunkNotFound
	}
	return s.store.OpenRaw(id)
}

func (s remoteChunkSink) reuse(id string, _ []byte) error {
	return ReuseChunk(s.store, id)
}

func ReuseChunk(store ChunkStore, id string) error {
	reuser, ok := store.(quorumChunkStore)
	if !ok {
		return nil
	}
	return reuser.Reuse(id)
}

func (s remoteChunkSink) put(id string, payload []byte, release func()) error {
	defer release()
	return s.store.PutRaw(id, payload)
}

func (remoteChunkSink) flush() error {
	return nil
}

type localChunkSink struct {
	mu      sync.Mutex
	dirs    dirSyncSet
	errs    []error
	pending sync.WaitGroup
	syncing chan struct{}
}

func newLocalChunkSink() *localChunkSink {
	return &localChunkSink{dirs: dirSyncSet{}, syncing: make(chan struct{}, chunkSyncParallelism)}
}

func (s *localChunkSink) open(id string) (io.ReadCloser, error) {
	return LocalChunkStore{}.OpenRaw(id)
}

func (s *localChunkSink) reuse(id string, _ []byte) error {
	path, err := localChunkPath(id)
	if err != nil {
		return err
	}

	s.addDirs(filepath.Dir(path))
	return nil
}

func (s *localChunkSink) put(id string, payload []byte, release func()) error {
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()

	if err := s.firstErr(); err != nil {
		return err
	}

	path, err := localChunkPath(id)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)

	s.syncing <- struct{}{}
	tmp, err := s.writeTemp(id, dir, payload)
	if err != nil {
		<-s.syncing
		return err
	}

	s.pending.Add(1)
	handedOff = true
	go func() {
		defer s.pending.Done()
		defer release()
		defer func() { <-s.syncing }()

		if err := commitChunkTemp(tmp, path, len(payload)); err != nil {
			s.fail(err)
			return
		}
		s.addDirs(dir)
	}()
	return nil
}

func (s *localChunkSink) writeTemp(id, dir string, payload []byte) (*os.File, error) {
	if err := s.ensureDir(id, dir); err != nil {
		return nil, err
	}

	tmp, err := writeChunkTemp(dir, payload)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return tmp, err
	}

	knownChunkDirs.forget(id)
	if err := s.ensureDir(id, dir); err != nil {
		return nil, err
	}
	return writeChunkTemp(dir, payload)
}

func (s *localChunkSink) ensureDir(id, dir string) error {
	if knownChunkDirs.contains(id) {
		return nil
	}

	created := dirSyncSet{}
	if err := ensureChunkDir(dir, created); err != nil {
		return err
	}
	s.addDirs(keysOf(created)...)

	knownChunkDirs.remember(id)
	return nil
}

func (s *localChunkSink) flush() error {
	s.pending.Wait()

	if err := s.firstErr(); err != nil {
		return err
	}
	return s.dirs.sync()
}

func (s *localChunkSink) addDirs(dirs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, dir := range dirs {
		s.dirs.add(dir)
	}
}

func (s *localChunkSink) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs = append(s.errs, err)
}

func (s *localChunkSink) firstErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return errors.Join(s.errs...)
}

func keysOf(set dirSyncSet) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	return keys
}

func putLocalChunk(hash string, payload []byte, dirs dirSyncSet) error {
	path, err := localChunkPath(hash)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		dirs.add(filepath.Dir(path))
		return nil
	}
	return writeChunkRaw(path, payload, dirs)
}

func ensureChunkDir(dir string, dirs dirSyncSet) error {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		_, err := os.Stat(d)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("stat %s: %w", d, err)
		}
		missing = append(missing, d)
		if parent := filepath.Dir(d); parent == d {
			break
		}
	}

	if len(missing) == 0 {
		return nil
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create chunk dir %s: %w", dir, err)
	}

	for _, created := range missing {
		dirs.add(filepath.Dir(created))
	}
	return nil
}

func writeChunkRaw(chunkPath string, data []byte, dirs dirSyncSet) error {
	dir := filepath.Dir(chunkPath)
	if err := ensureChunkDir(dir, dirs); err != nil {
		return err
	}

	tmp, err := writeChunkTemp(dir, data)
	if err != nil {
		return err
	}
	if err := commitChunkTemp(tmp, chunkPath, len(data)); err != nil {
		return err
	}

	dirs.add(dir)
	return nil
}

func writeChunkTemp(dir string, data []byte) (*os.File, error) {
	tmp, err := os.CreateTemp(dir, ".chunk-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp chunk in %s: %w", dir, err)
	}

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, fmt.Errorf("write temp chunk %s: %w", tmp.Name(), err)
	}
	return tmp, nil
}

func commitChunkTemp(tmp *os.File, chunkPath string, size int) error {
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if config.SyncWrites() {
		if err := syncChunkFile(tmp); err != nil {
			_ = tmp.Close()
			cleanup()
			return fmt.Errorf("sync temp chunk %s: %w", tmpName, err)
		}
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp chunk %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, chunkPath); err != nil {
		cleanup()
		return fmt.Errorf("rename chunk into %s: %w", chunkPath, err)
	}

	diskspace.AddUsage(int64(size))
	return nil
}
