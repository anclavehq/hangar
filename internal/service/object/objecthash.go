package object

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
	"github.com/zeebo/blake3"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/idleticker"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/pkg/ioutils"
)

const (
	objectHashQueueSize    = 4096
	objectHashOverflowCap  = 1 << 16
	objectHashRetryCap     = 1024
	objectHashMaxAttempts  = 5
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

type objectHashRetry struct {
	attempts int
	due      time.Time
}

type objectHashBackfill struct {
	queue         chan objectHashTarget
	running       atomic.Bool
	needsScan     atomic.Bool
	pendingWrites atomic.Int64
	scanTicker    *idleticker.Ticker

	mu       sync.Mutex
	overflow map[objectHashTarget]struct{}
	retries  map[objectHashTarget]objectHashRetry
}

var hashBackfill = newObjectHashBackfill(objectHashQueueSize)

func newObjectHashBackfill(queueSize int) *objectHashBackfill {
	return &objectHashBackfill{
		queue:      make(chan objectHashTarget, queueSize),
		scanTicker: idleticker.New(objectHashScanInterval),
	}
}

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

	target := objectHashTarget{bucket: bucketName, key: m.Key, versionID: m.VersionID}
	select {
	case b.queue <- target:
	default:
		b.addOverflow(target)
	}
}

func (b *objectHashBackfill) addOverflow(target objectHashTarget) {
	defer b.scanTicker.Notify()

	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.overflow) >= objectHashOverflowCap {
		b.needsScan.Store(true)
		return
	}
	if b.overflow == nil {
		b.overflow = make(map[objectHashTarget]struct{})
	}
	b.overflow[target] = struct{}{}
}

func (b *objectHashBackfill) hasDeferredWork() bool {
	if b.needsScan.Load() {
		return true
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	return len(b.overflow) > 0 || len(b.retries) > 0
}

func (b *objectHashBackfill) takeOverflow() []objectHashTarget {
	b.mu.Lock()
	defer b.mu.Unlock()

	targets := make([]objectHashTarget, 0, len(b.overflow))
	for t := range b.overflow {
		targets = append(targets, t)
	}
	clear(b.overflow)
	return targets
}

func (b *objectHashBackfill) scheduleRetry(target objectHashTarget, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()

	retry, known := b.retries[target]
	if !known && len(b.retries) >= objectHashRetryCap {
		log.Warn().Str("bucket", target.bucket).Str("key", target.key).Msg("Object hash retry set full, dropping target")
		return
	}

	retry.attempts++
	if retry.attempts >= objectHashMaxAttempts {
		delete(b.retries, target)
		log.Warn().Str("bucket", target.bucket).Str("key", target.key).Int("attempts", retry.attempts).Msg("Giving up on object hash backfill")
		return
	}

	if b.retries == nil {
		b.retries = make(map[objectHashTarget]objectHashRetry)
	}
	retry.due = now.Add(objectHashScanInterval << retry.attempts)
	b.retries[target] = retry
}

func (b *objectHashBackfill) clearRetry(target objectHashTarget) {
	b.mu.Lock()
	defer b.mu.Unlock()

	delete(b.retries, target)
}

func (b *objectHashBackfill) dueRetries(now time.Time) []objectHashTarget {
	b.mu.Lock()
	defer b.mu.Unlock()

	var due []objectHashTarget
	for t, retry := range b.retries {
		if !retry.due.After(now) {
			due = append(due, t)
		}
	}
	return due
}

func StartObjectHashBackfill(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	hashBackfill.running.Store(true)
	defer hashBackfill.running.Store(false)
	hashBackfill.needsScan.Store(true)

	defer hashBackfill.scanTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case target := <-hashBackfill.queue:
			hashBackfill.process(ctx, target)
		case <-hashBackfill.scanTicker.Woken():
		case <-hashBackfill.scanTicker.C(hashBackfill.hasDeferredWork()):
			if len(hashBackfill.queue) == 0 {
				hashBackfill.catchUp(ctx, time.Now())
			}
		}
	}
}

func (b *objectHashBackfill) catchUp(ctx context.Context, now time.Time) {
	for _, target := range b.takeOverflow() {
		b.process(ctx, target)
	}
	for _, target := range b.dueRetries(now) {
		b.process(ctx, target)
	}
	if b.needsScan.Swap(false) {
		b.scanPending(ctx)
	}
}

func (b *objectHashBackfill) process(ctx context.Context, target objectHashTarget) {
	if !b.waitForIdle(ctx) {
		return
	}

	err := b.backfill(ctx, target)
	if err == nil {
		b.clearRetry(target)
		return
	}
	if ctx.Err() != nil {
		return
	}

	log.Warn().Err(err).Str("bucket", target.bucket).Str("key", target.key).Msg("Object hash backfill failed")
	b.scheduleRetry(target, time.Now())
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

func (b *objectHashBackfill) writesActive() bool {
	return b.pendingWrites.Load() > 0 || storage.WritesActive()
}

func (b *objectHashBackfill) waitForIdle(ctx context.Context) bool {
	if !b.writesActive() {
		return true
	}

	ticker := time.NewTicker(objectHashIdlePoll)
	defer ticker.Stop()

	for b.writesActive() {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return true
}

func (b *objectHashBackfill) backfill(ctx context.Context, t objectHashTarget) error {
	m, err := loadObjectHashTarget(t)
	if errors.Is(err, storage.ErrMetadataNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return nil
	}
	if err != nil || m == nil {
		return err
	}

	_, err = resolveObjectHash(ctx, t.bucket, m, func(w io.Writer) io.Writer {
		return &idlePacedWriter{ctx: ctx, backfill: b, dst: w, every: int64(config.ChunkSize())}
	})
	return err
}

type idlePacedWriter struct {
	ctx      context.Context
	backfill *objectHashBackfill
	dst      io.Writer
	every    int64
	written  int64
}

func (w *idlePacedWriter) Write(p []byte) (int, error) {
	if w.written >= w.every {
		if !w.backfill.waitForIdle(w.ctx) {
			return 0, fmt.Errorf("pause object hash for foreground writes: %w", w.ctx.Err())
		}
		w.written = 0
	}

	n, err := w.dst.Write(p)
	w.written += int64(n)
	return n, err
}

func loadObjectHashTarget(t objectHashTarget) (*storage.Metadatas, error) {
	if t.versionID == "" {
		return currentObject(t.bucket, t.key)
	}
	return GetVersionMetadata(t.bucket, t.key, t.versionID)
}

func ResolveObjectHash(ctx context.Context, bucketName string, m *storage.Metadatas) (string, error) {
	return resolveObjectHash(ctx, bucketName, m, func(w io.Writer) io.Writer { return w })
}

func resolveObjectHash(ctx context.Context, bucketName string, m *storage.Metadatas, pace func(io.Writer) io.Writer) (string, error) {
	if m.ObjectHash != "" || m.IsDeleteMarker {
		return m.ObjectHash, nil
	}

	hash, err := computeObjectHash(ctx, m, pace)
	if err != nil {
		return "", err
	}

	if err := storeObjectHash(bucketName, m, hash); err != nil {
		return "", err
	}

	m.ObjectHash = hash
	return hash, nil
}

func computeObjectHash(ctx context.Context, m *storage.Metadatas, pace func(io.Writer) io.Writer) (string, error) {
	hasher := blake3.New()

	reader := ioutils.NewCancelableReader(ctx, NewChunkReaderAt(m, 0))
	defer reader.Close()

	n, err := io.Copy(pace(hasher), reader)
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
