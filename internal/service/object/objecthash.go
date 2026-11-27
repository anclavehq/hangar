package object

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
	"github.com/zeebo/blake3"

	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/pkg/ioutils"
)

const (
	objectHashQueueSize    = 4096
	objectHashIdlePoll     = 50 * time.Millisecond
	objectHashScanInterval = 5 * time.Second
	objectHashScanBatch    = 256
)

var errObjectHashTargetChanged = errors.New("object changed before its hash was stored")

type objectHashTarget struct {
	bucket    string
	key       string
	versionID string
}

type objectHashBackfill struct {
	queue         chan objectHashTarget
	running       atomic.Bool
	needsScan     atomic.Bool
	pendingWrites atomic.Int64
}

var hashBackfill = &objectHashBackfill{queue: make(chan objectHashTarget, objectHashQueueSize)}

func objectHashDeferrable(sse *ssePutCtx) bool {
	return sse.encParams == nil && storage.InlineSupported()
}

func (b *objectHashBackfill) beginWrite() func() {
	b.pendingWrites.Add(1)
	return func() { b.pendingWrites.Add(-1) }
}

func (b *objectHashBackfill) enqueue(bucketName string, m *storage.Metadatas) {
	if !b.running.Load() {
		b.needsScan.Store(true)
		return
	}

	select {
	case b.queue <- objectHashTarget{bucket: bucketName, key: m.Key, versionID: m.VersionID}:
	default:
		b.needsScan.Store(true)
	}
}

func StartObjectHashBackfill(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	hashBackfill.running.Store(true)
	defer hashBackfill.running.Store(false)
	hashBackfill.needsScan.Store(true)

	scanTicker := time.NewTicker(objectHashScanInterval)
	defer scanTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case target := <-hashBackfill.queue:
			hashBackfill.process(ctx, target)
		case <-scanTicker.C:
			if len(hashBackfill.queue) == 0 && hashBackfill.needsScan.Swap(false) {
				hashBackfill.scanPending(ctx)
			}
		}
	}
}

func (b *objectHashBackfill) process(ctx context.Context, target objectHashTarget) {
	if !b.waitForIdle(ctx) {
		return
	}
	if err := backfillObjectHash(ctx, target); err != nil && ctx.Err() == nil {
		log.Warn().Err(err).Str("bucket", target.bucket).Str("key", target.key).Msg("Object hash backfill failed")
	}
}

func (b *objectHashBackfill) scanPending(ctx context.Context) {
	var cursor []byte
	for ctx.Err() == nil {
		pending, err := storage.ListPendingObjectHashes(cursor, objectHashScanBatch)
		if err != nil {
			log.Warn().Err(err).Msg("Object hash backfill scan failed")
			b.needsScan.Store(true)
			return
		}
		if len(pending) == 0 {
			return
		}

		for _, p := range pending {
			b.process(ctx, objectHashTarget{bucket: p.Bucket, key: p.Key})
		}
		cursor = pending[len(pending)-1].Cursor()
	}
}

func (b *objectHashBackfill) waitForIdle(ctx context.Context) bool {
	if b.pendingWrites.Load() == 0 {
		return true
	}

	ticker := time.NewTicker(objectHashIdlePoll)
	defer ticker.Stop()

	for b.pendingWrites.Load() > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return true
}

func backfillObjectHash(ctx context.Context, t objectHashTarget) error {
	m, err := loadObjectHashTarget(t)
	if errors.Is(err, storage.ErrMetadataNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return nil
	}
	if err != nil || m == nil {
		return err
	}

	_, err = ResolveObjectHash(ctx, t.bucket, m)
	return err
}

func loadObjectHashTarget(t objectHashTarget) (*storage.Metadatas, error) {
	if t.versionID == "" {
		return currentObject(t.bucket, t.key)
	}
	return GetVersionMetadata(t.bucket, t.key, t.versionID)
}

func ResolveObjectHash(ctx context.Context, bucketName string, m *storage.Metadatas) (string, error) {
	if m.ObjectHash != "" || m.IsDeleteMarker {
		return m.ObjectHash, nil
	}

	hash, err := computeObjectHash(ctx, m)
	if err != nil {
		return "", err
	}

	if err := storeObjectHash(bucketName, m, hash); err != nil {
		return "", err
	}

	m.ObjectHash = hash
	return hash, nil
}

func computeObjectHash(ctx context.Context, m *storage.Metadatas) (string, error) {
	hasher := blake3.New()

	reader := ioutils.NewCancelableReader(ctx, NewChunkReaderAt(m, 0))
	defer reader.Close()

	n, err := io.Copy(hasher, reader)
	if err != nil {
		return "", fmt.Errorf("hash object %s: %w", m.Key, err)
	}
	if n != m.Size {
		return "", fmt.Errorf("hash object %s: read %d bytes, want %d", m.Key, n, m.Size)
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func storeObjectHash(bucketName string, hashed *storage.Metadatas, hash string) error {
	_, err := mutateMetadata(bucketName, hashed.Key, hashed.VersionID, func(m *storage.Metadatas) error {
		if m.ObjectHash != "" || !sameObjectContent(m, hashed) {
			return errObjectHashTargetChanged
		}
		m.ObjectHash = hash
		return nil
	})

	switch {
	case err == nil,
		errors.Is(err, errObjectHashTargetChanged),
		errors.Is(err, storage.ErrMetadataNotFound),
		errors.Is(err, storage.ErrVersionNotFound):
		return nil
	default:
		return fmt.Errorf("store object hash %s/%s: %w", bucketName, hashed.Key, err)
	}
}

func sameObjectContent(a, b *storage.Metadatas) bool {
	return a.Size == b.Size &&
		a.IsDeleteMarker == b.IsDeleteMarker &&
		a.InlineID == b.InlineID &&
		slices.Equal(a.ChunkHashes, b.ChunkHashes)
}
