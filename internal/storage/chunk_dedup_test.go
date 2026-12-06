package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

func countChunkFiles(t *testing.T) int {
	t.Helper()

	count := 0
	err := filepath.WalkDir(config.ChunksPath(), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk chunks: %v", err)
	}
	return count
}

func ingestChunks(t *testing.T, body []byte, enc *EncryptParams) []string {
	t.Helper()

	ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(body), config.ChunksPath(), enc)
	if err != nil {
		t.Fatalf("ChunkAndHashOpts: %v", err)
	}
	t.Cleanup(func() { UnpinChunks(ids) })
	return ids
}

func readPlainChunk(t *testing.T, id string) []byte {
	t.Helper()

	rc, err := OpenChunk(id)
	if err != nil {
		t.Fatalf("OpenChunk %s: %v", id, err)
	}
	defer rc.Close()

	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read chunk %s: %v", id, err)
	}
	return data
}

func plantChunkFile(t *testing.T, id string, stored []byte) {
	t.Helper()

	path := config.ChunkHashToPath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, stored, 0o644); err != nil {
		t.Fatalf("plant chunk %s: %v", id, err)
	}
}

func TestDedupHitWritesNoSecondFile(t *testing.T) {
	tests := []struct {
		name     string
		compress bool
		sealed   bool
	}{
		{name: "plain raw"},
		{name: "plain compressed", compress: true},
		{name: "sealed raw", sealed: true},
		{name: "sealed compressed", sealed: true, compress: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, tc.compress)

			var enc *EncryptParams
			if tc.sealed {
				enc = testEncryptParams(t)
			}

			body := chunkTestPayload(t, payloadCompressible, 3*1024)
			first := ingestChunks(t, body, enc)
			files := countChunkFiles(t)

			rec := recordChunkSyncs(t)
			second := ingestChunks(t, body, enc)

			if strings.Join(first, ",") != strings.Join(second, ",") {
				t.Fatalf("second ingest ids=%v want %v", second, first)
			}
			if rec.fileSyncs != 0 {
				t.Fatalf("dedup hit wrote %d chunk files", rec.fileSyncs)
			}
			if got := countChunkFiles(t); got != files {
				t.Fatalf("chunk files=%d after dedup hit, want %d", got, files)
			}
		})
	}
}

func TestCraftedCollisionIsStoredSeparately(t *testing.T) {
	tests := []struct {
		name     string
		compress bool
		planted  int
	}{
		{name: "raw first probe", planted: 1},
		{name: "compressed first probe", compress: true, planted: 1},
		{name: "raw probe chain", planted: 3},
		{name: "compressed probe chain", compress: true, planted: 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, tc.compress)

			plain := chunkTestPayload(t, payloadRandom, 1024)
			twin := testutil.CollidingChunk(t, plain)
			base := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(plain))
			if twinID := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(twin)); twinID != base {
				t.Fatalf("twin id=%s want %s", twinID, base)
			}

			for probe := 0; probe < tc.planted; probe++ {
				decoy := append(bytes.Clone(twin[:len(twin)-1]), byte(probe))
				plantChunkFile(t, collisionChunkID(base, probe), framed(ChunkLayoutV3, decoy))
			}

			ids := ingestChunks(t, plain, nil)

			want := collisionChunkID(base, tc.planted)
			if len(ids) != 1 || ids[0] != want {
				t.Fatalf("ids=%v want [%s]", ids, want)
			}
			if got := readPlainChunk(t, ids[0]); !bytes.Equal(got, plain) {
				t.Fatal("collided chunk does not read back its own content")
			}
			for probe := 0; probe < tc.planted; probe++ {
				decoy := append(bytes.Clone(twin[:len(twin)-1]), byte(probe))
				if got := readPlainChunk(t, collisionChunkID(base, probe)); !bytes.Equal(got, decoy) {
					t.Fatalf("planted chunk at probe %d was overwritten", probe)
				}
			}
			if !VerifyStoredChunk(ids[0], readChunkFile(t, ids[0])) {
				t.Fatal("collided chunk fails verification")
			}
		})
	}
}

func TestRealCrcCollisionKeepsBothContents(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, true)

	plain := chunkTestPayload(t, payloadCompressible, 1024)
	twin := testutil.CollidingChunk(t, plain)

	first := ingestChunks(t, plain, nil)
	second := ingestChunks(t, twin, nil)
	again := ingestChunks(t, twin, nil)

	if first[0] == second[0] {
		t.Fatalf("colliding content shares chunk %s", first[0])
	}
	if second[0] != collisionChunkID(first[0], 1) {
		t.Fatalf("second id=%s want %s", second[0], collisionChunkID(first[0], 1))
	}
	if again[0] != second[0] {
		t.Fatalf("re-ingesting the twin got %s, want dedup onto %s", again[0], second[0])
	}
	if !bytes.Equal(readPlainChunk(t, first[0]), plain) || !bytes.Equal(readPlainChunk(t, second[0]), twin) {
		t.Fatal("colliding chunks do not read back their own content")
	}
}

func TestSealedCollisionIsStoredSeparately(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)
	enc := testEncryptParams(t)

	plain := chunkTestPayload(t, payloadRandom, 1024)
	encoder, err := newChunkEncoder(enc)
	if err != nil {
		t.Fatalf("encoder: %v", err)
	}
	frame := append(make([]byte, chunkHeaderLen), plain...)
	base, sealed, err := encoder.encode(frame, 0)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	sealed = bytes.Clone(sealed)
	encoder.release()

	decoy := bytes.Clone(sealed)
	decoy[len(decoy)-1] ^= 1
	plantChunkFile(t, base, decoy)

	ids := ingestChunks(t, plain, enc)
	if want := collisionChunkID(base, 1); len(ids) != 1 || ids[0] != want {
		t.Fatalf("ids=%v want [%s]", ids, want)
	}
	if !bytes.Equal(readChunkFile(t, ids[0]), sealed) {
		t.Fatal("sealed chunk stored under the probe id differs from the encoded payload")
	}
	if !bytes.Equal(readChunkFile(t, base), decoy) {
		t.Fatal("existing sealed file was overwritten")
	}
	if got := readChunk(t, ids[0], enc, 0, int64(len(plain))); !bytes.Equal(got, plain) {
		t.Fatal("sealed chunk does not decrypt to its plaintext")
	}
}

func TestUnreadableExistingChunkCountsAsCollision(t *testing.T) {
	tests := []struct {
		name   string
		stored func(plain []byte) []byte
	}{
		{name: "empty file", stored: func([]byte) []byte { return nil }},
		{name: "truncated header", stored: func([]byte) []byte { return []byte("HG") }},
		{name: "v2 header", stored: func(plain []byte) []byte { return framed(ChunkLayoutV2, plain) }},
		{name: "sealed flag", stored: func(plain []byte) []byte {
			header := chunkHeader(ChunkLayoutV3, chunkFlagSealed)
			return append(header[:], plain...)
		}},
		{name: "corrupt zstd body", stored: func(plain []byte) []byte {
			header := chunkHeader(ChunkLayoutV3, chunkFlagZstd)
			return append(append(header[:], zstdFrameMagic...), plain...)
		}},
		{name: "longer body", stored: func(plain []byte) []byte { return framed(ChunkLayoutV3, append(bytes.Clone(plain), 'x')) }},
		{name: "shorter body", stored: func(plain []byte) []byte { return framed(ChunkLayoutV3, plain[:len(plain)-1]) }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			plain := chunkTestPayload(t, payloadRandom, 1024)
			base := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(plain))
			planted := tc.stored(plain)
			plantChunkFile(t, base, planted)

			ids := ingestChunks(t, plain, nil)
			if want := collisionChunkID(base, 1); ids[0] != want {
				t.Fatalf("ids=%v want [%s]", ids, want)
			}
			if !bytes.Equal(readChunkFile(t, base), planted) {
				t.Fatal("existing file was overwritten")
			}
		})
	}
}

func TestCollisionProbesAreBounded(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	plain := chunkTestPayload(t, payloadRandom, 1024)
	base := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(plain))
	for probe := 0; probe <= maxChunkCollisionProbes; probe++ {
		plantChunkFile(t, collisionChunkID(base, probe), framed(ChunkLayoutV3, []byte("decoy")))
	}

	_, _, _, err := ChunkAndHashOpts(bytes.NewReader(plain), config.ChunksPath(), nil)
	if !errors.Is(err, errChunkCollisionLimit) {
		t.Fatalf("err=%v want errChunkCollisionLimit", err)
	}
	for probe := 0; probe <= maxChunkCollisionProbes; probe++ {
		if IsChunkPinned(collisionChunkID(base, probe)) {
			t.Fatalf("probe %d still pinned after the failed write", probe)
		}
	}
}

func TestConcurrentIdenticalWritesStoreOneCopy(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, true)
	rec := recordChunkSyncs(t)

	const (
		writers = 8
		chunks  = 6
	)
	body := distinctChunkBody(chunks)

	results := make([][]string, writers)
	errs := make([]error, writers)
	var start, done sync.WaitGroup
	start.Add(1)
	for w := 0; w < writers; w++ {
		done.Add(1)
		go func(w int) {
			defer done.Done()
			start.Wait()
			results[w], _, _, errs[w] = ChunkAndHashOpts(bytes.NewReader(body), config.ChunksPath(), nil)
		}(w)
	}
	start.Done()
	done.Wait()

	for w := 0; w < writers; w++ {
		if errs[w] != nil {
			t.Fatalf("writer %d: %v", w, errs[w])
		}
		UnpinChunks(results[w])
		if strings.Join(results[w], ",") != strings.Join(results[0], ",") {
			t.Fatalf("writer %d ids=%v want %v", w, results[w], results[0])
		}
	}

	if rec.fileSyncs != chunks {
		t.Fatalf("chunk files written=%d want %d", rec.fileSyncs, chunks)
	}
	if got := countChunkFiles(t); got != chunks {
		t.Fatalf("chunk files=%d want %d", got, chunks)
	}
	if temps := leftoverTempFiles(t); len(temps) != 0 {
		t.Fatalf("temp files left behind: %v", temps)
	}
}

func TestConcurrentCollidingWritesKeepBothFiles(t *testing.T) {
	for round := 0; round < 10; round++ {
		t.Run(fmt.Sprintf("round %d", round), func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			plain := chunkTestPayload(t, payloadRandom, 1024)
			contents := [][]byte{plain, testutil.CollidingChunk(t, plain)}
			base := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(plain))

			ids := make([]string, len(contents))
			errs := make([]error, len(contents))
			var start, done sync.WaitGroup
			start.Add(1)
			for i := range contents {
				done.Add(1)
				go func(i int) {
					defer done.Done()
					start.Wait()

					var got []string
					got, _, _, errs[i] = ChunkAndHashOpts(bytes.NewReader(contents[i]), config.ChunksPath(), nil)
					if len(got) == 1 {
						ids[i] = got[0]
					}
					UnpinChunks(got)
				}(i)
			}
			start.Done()
			done.Wait()

			for i := range contents {
				if errs[i] != nil {
					t.Fatalf("writer %d: %v", i, errs[i])
				}
				if !bytes.Equal(readPlainChunk(t, ids[i]), contents[i]) {
					t.Fatalf("writer %d reads back foreign content from %s", i, ids[i])
				}
			}

			want := map[string]bool{base: true, collisionChunkID(base, 1): true}
			if ids[0] == ids[1] || !want[ids[0]] || !want[ids[1]] {
				t.Fatalf("ids=%v want %s and its first probe", ids, base)
			}
			if got := countChunkFiles(t); got != 2 {
				t.Fatalf("chunk files=%d want 2", got)
			}
		})
	}
}

func TestChunkClaimSerializesSameID(t *testing.T) {
	release := claimChunk("a.v3")

	acquired := make(chan struct{})
	go func() {
		claimChunk("a.v3")()
		close(acquired)
	}()

	other := claimChunk("b.v3")
	other()

	select {
	case <-acquired:
		t.Fatal("second claim on the same id did not wait")
	default:
	}

	release()
	<-acquired
}

type memChunkStore struct {
	mu     sync.Mutex
	chunks map[string][]byte
	puts   int
}

func (s *memChunkStore) PutRaw(hash string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.chunks[hash]; !exists {
		s.chunks[hash] = bytes.Clone(payload)
		s.puts++
	}
	return nil
}

func (s *memChunkStore) OpenRaw(hash string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, ok := s.chunks[hash]
	if !ok {
		return nil, ErrChunkNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *memChunkStore) Exists(hash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, ok := s.chunks[hash]
	return ok, nil
}

func (s *memChunkStore) Delete(hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.chunks, hash)
	return nil
}

func TestRemoteSinkDedupsAndSeparatesCollisions(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, true)

	store := &memChunkStore{chunks: map[string][]byte{}}
	SetChunkStore(store)
	t.Cleanup(func() { SetChunkStore(nil) })

	plain := chunkTestPayload(t, payloadCompressible, 1024)
	twin := testutil.CollidingChunk(t, plain)

	first := ingestChunks(t, plain, nil)
	repeat := ingestChunks(t, plain, nil)
	collided := ingestChunks(t, twin, nil)

	if repeat[0] != first[0] {
		t.Fatalf("repeat id=%s want dedup onto %s", repeat[0], first[0])
	}
	if want := collisionChunkID(first[0], 1); collided[0] != want {
		t.Fatalf("collided id=%s want %s", collided[0], want)
	}
	if store.puts != 2 {
		t.Fatalf("remote puts=%d want 2", store.puts)
	}
	if !bytes.Equal(readPlainChunk(t, first[0]), plain) || !bytes.Equal(readPlainChunk(t, collided[0]), twin) {
		t.Fatal("remote chunks do not read back their own content")
	}
}

type quorumMemChunkStore struct {
	*memChunkStore
	reused   []string
	reuseErr error
}

func (s *quorumMemChunkStore) Reuse(hash string) error {
	s.reused = append(s.reused, hash)
	return s.reuseErr
}

func TestRemoteSinkRestoresQuorumOnDedupHit(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, true)

	store := &quorumMemChunkStore{memChunkStore: &memChunkStore{chunks: map[string][]byte{}}}
	SetChunkStore(store)
	t.Cleanup(func() { SetChunkStore(nil) })

	plain := chunkTestPayload(t, payloadCompressible, 1024)
	first := ingestChunks(t, plain, nil)
	if len(store.reused) != 0 {
		t.Fatalf("a fresh chunk was reused: %v", store.reused)
	}

	ingestChunks(t, plain, nil)
	if len(store.reused) != 1 || store.reused[0] != first[0] {
		t.Fatalf("reused=%v want [%s]", store.reused, first[0])
	}

	store.reuseErr = ErrDrivesUnavailable
	_, _, _, err := ChunkAndHashOpts(bytes.NewReader(plain), config.ChunksPath(), nil)
	if !errors.Is(err, ErrDrivesUnavailable) {
		t.Fatalf("dedup onto a chunk below quorum: err=%v, want ErrDrivesUnavailable", err)
	}
}
