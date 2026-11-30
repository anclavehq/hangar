package accesslog

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anclavehq/hangar/internal/idleticker"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/phuslu/log"
)

type Record struct {
	When         time.Time
	SourceBucket string
	RemoteIP     string
	AccessKey    string
	RequestID    string
	Method       string
	Path         string
	Key          string
	Status       int
	BytesSent    int64
	ObjectSize   int64
	TotalMillis  int64
	UserAgent    string
	Referer      string
}

const (
	flushInterval     = 5 * time.Second
	maxBatchRecords   = 1000
	maxPendingRecords = 100000

	configWarningInterval = time.Minute
)

type warningLimiter struct {
	mu         sync.Mutex
	interval   time.Duration
	lastLogged time.Time
	suppressed int
}

func (l *warningLimiter) allow(now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.lastLogged.IsZero() && now.Sub(l.lastLogged) < l.interval {
		l.suppressed++
		return 0, false
	}

	suppressed := l.suppressed
	l.lastLogged = now
	l.suppressed = 0
	return suppressed, true
}

type writer struct {
	mu      sync.Mutex
	buf     map[string][]Record
	flushCh chan struct{}
	ticker  *idleticker.Ticker
	stop    chan struct{}
	wg      sync.WaitGroup
}

var (
	w              = newWriter()
	startMu        sync.Mutex
	running        bool
	configWarnings = &warningLimiter{interval: configWarningInterval}
	flushWarnings  = &warningLimiter{interval: configWarningInterval}
	dropWarnings   = &warningLimiter{interval: configWarningInterval}

	droppedRecords atomic.Int64
)

func DroppedRecords() int64 {
	return droppedRecords.Load()
}

func newWriter() *writer {
	return &writer{
		buf:     map[string][]Record{},
		flushCh: make(chan struct{}, 1),
		ticker:  idleticker.New(flushInterval),
		stop:    make(chan struct{}),
	}
}

func Start() {
	startMu.Lock()
	defer startMu.Unlock()
	if running {
		return
	}
	running = true
	w.stop = make(chan struct{})
	w.wg.Add(1)
	go w.loop()
}

func Stop() {
	startMu.Lock()
	defer startMu.Unlock()
	if !running {
		return
	}
	running = false
	close(w.stop)
	w.wg.Wait()
}

func Enqueue(r Record) {
	cfg, err := bucket.CachedLogging(r.SourceBucket)
	if err != nil {
		if suppressed, ok := configWarnings.allow(time.Now()); ok {
			log.Warn().Err(err).Str("bucket", r.SourceBucket).Int("suppressed_warnings", suppressed).Msg("accesslog: failed to load logging configuration")
		}
		return
	}
	if cfg == nil || cfg.TargetBucket == r.SourceBucket {
		return
	}

	w.mu.Lock()
	wasEmpty := len(w.buf) == 0
	pending := capPending(r.SourceBucket, append(w.buf[r.SourceBucket], r))
	w.buf[r.SourceBucket] = pending
	full := len(pending) >= maxBatchRecords
	w.mu.Unlock()

	if wasEmpty {
		w.ticker.Notify()
	}
	if !full {
		return
	}

	select {
	case w.flushCh <- struct{}{}:
	default:
	}
}

func (w *writer) loop() {
	defer w.wg.Done()
	defer w.ticker.Stop()
	for {
		select {
		case <-w.stop:
			w.flush()
			return
		case <-w.ticker.Woken():
		case <-w.ticker.C(w.hasPending()):
			w.flush()
		case <-w.flushCh:
			w.flush()
		}
	}
}

func (w *writer) hasPending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return len(w.buf) > 0
}

func (w *writer) flush() {
	w.mu.Lock()
	if len(w.buf) == 0 {
		w.mu.Unlock()
		return
	}
	pending := w.buf
	w.buf = map[string][]Record{}
	w.mu.Unlock()

	for src, recs := range pending {
		cfg, err := bucket.CachedLogging(src)
		if err != nil {
			if suppressed, ok := flushWarnings.allow(time.Now()); ok {
				log.Warn().Err(err).Str("bucket", src).Int("records", len(recs)).Int("suppressed_warnings", suppressed).Msg("accesslog: failed to load logging configuration, retrying later")
			}
			w.requeue(src, recs)
			continue
		}
		if cfg == nil {
			continue
		}

		exists, err := object.BucketExists(cfg.TargetBucket)
		if err == nil && !exists {
			dropRecords(src, len(recs), "target bucket no longer exists")
			continue
		}

		for start := 0; start < len(recs); start += maxBatchRecords {
			batch := recs[start:min(start+maxBatchRecords, len(recs))]
			if err := writeBatch(cfg.TargetBucket, cfg.TargetPrefix, batch); err != nil {
				if suppressed, ok := flushWarnings.allow(time.Now()); ok {
					log.Warn().Err(err).Str("source_bucket", src).Str("target_bucket", cfg.TargetBucket).Int("records", len(recs)-start).Int("suppressed_warnings", suppressed).Msg("accesslog: failed to write batch, retrying later")
				}
				w.requeue(src, recs[start:])
				break
			}
		}
	}
}

func capPending(src string, recs []Record) []Record {
	overflow := len(recs) - maxPendingRecords
	if overflow <= 0 {
		return recs
	}

	dropRecords(src, overflow, "pending buffer full, dropping oldest records")
	return recs[overflow:]
}

func dropRecords(src string, count int, reason string) {
	total := droppedRecords.Add(int64(count))
	if suppressed, ok := dropWarnings.allow(time.Now()); ok {
		log.Error().Str("source_bucket", src).Int("dropped_records", count).Int64("dropped_total", total).Int("suppressed_warnings", suppressed).Msg("accesslog: " + reason)
	}
}

func (w *writer) requeue(src string, recs []Record) {
	w.mu.Lock()
	defer w.mu.Unlock()

	merged := append(append([]Record(nil), recs...), w.buf[src]...)
	w.buf[src] = capPending(src, merged)
}

func writeBatch(target, prefix string, recs []Record) error {
	var buf bytes.Buffer
	for _, r := range recs {
		buf.WriteString(formatRecord(&r))
		buf.WriteByte('\n')
	}

	now := time.Now().UTC()
	uniq := make([]byte, 8)
	if _, err := rand.Read(uniq); err != nil {
		return fmt.Errorf("generate log object suffix: %w", err)
	}
	key := fmt.Sprintf("%s%s-%s", prefix, now.Format("2006-01-02-15-04-05"), hex.EncodeToString(uniq))

	body := buf.Bytes()
	if _, err := object.PutObject(&object.PutObjectRequest{
		Bucket:        target,
		Key:           key,
		Body:          bytes.NewReader(body),
		ContentLength: int64(len(body)),
		ContentType:   "text/plain",
	}); err != nil {
		return fmt.Errorf("put log object %s/%s: %w", target, key, err)
	}
	return nil
}

func formatRecord(r *Record) string {
	ts := r.When.UTC().Format("[02/Jan/2006:15:04:05 +0000]")
	q := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	return fmt.Sprintf("- %s %s %s %s %s %s %s %q %d - %d %d %d - %q %q -",
		q(r.SourceBucket), ts, q(r.RemoteIP), q(r.AccessKey), q(r.RequestID),
		q(r.Method), q(r.Key),
		fmt.Sprintf("%s %s HTTP/1.1", r.Method, r.Path),
		r.Status, r.BytesSent, r.ObjectSize, r.TotalMillis,
		r.UserAgent, r.Referer,
	)
}
