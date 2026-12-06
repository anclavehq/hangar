package storage

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

func storeIdleChunk(t *testing.T) (string, string) {
	t.Helper()
	testutil.SetupDB(t)
	setupChunker(t, false)

	ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(chunkTestPayload(t, payloadCompressible, 1024)), config.ChunksPath(), nil)
	if err != nil {
		t.Fatalf("ChunkAndHashOpts: %v", err)
	}
	UnpinChunks(ids)
	if len(ids) != 1 {
		t.Fatalf("chunks=%d want 1", len(ids))
	}
	return ids[0], config.ChunkHashToPath(ids[0])
}

func ageChunk(t *testing.T, path string, age time.Duration) {
	t.Helper()
	old := time.Now().Add(-age)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("age chunk: %v", err)
	}
}

func corruptChunk(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read chunk: %v", err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("corrupt chunk: %v", err)
	}
}

func TestTouchVerifiesAnIdleCopyAndQuarantinesItWhenDamaged(t *testing.T) {
	id, path := storeIdleChunk(t)
	corruptChunk(t, path)
	ageChunk(t, path, 2*touchVerifyAge)

	present, err := LocalChunkStore{}.Touch(id)

	if err != nil || present {
		t.Fatalf("touch damaged idle copy: present=%v err=%v", present, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("damaged copy still in place: %v", err)
	}
}

func TestTouchKeepsASoundIdleCopy(t *testing.T) {
	id, path := storeIdleChunk(t)
	ageChunk(t, path, 2*touchVerifyAge)

	present, err := LocalChunkStore{}.Touch(id)

	if err != nil || !present {
		t.Fatalf("touch sound idle copy: present=%v err=%v", present, err)
	}
}

func TestTouchSkipsVerifyingARecentCopy(t *testing.T) {
	id, path := storeIdleChunk(t)
	corruptChunk(t, path)

	present, err := LocalChunkStore{}.Touch(id)

	if err != nil || !present {
		t.Fatalf("touch recent copy: present=%v err=%v", present, err)
	}
}
