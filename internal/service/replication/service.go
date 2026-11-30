package replication

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/object"
)

const (
	consumerPrefix     = "repl:"
	defaultConcurrency = 4

	defaultMetricsInterval = 15 * time.Second
)

type Config struct {
	Concurrency int
	Saturated   func() bool
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	QueueLimit  uint64

	HealInterval time.Duration
	HealGrace    time.Duration
	Now          func() time.Time

	MetricsInterval time.Duration
	Observe         func(TargetStatus)
	Forget          func(bucketName, target string)
}

type Service struct {
	outbox *events.Outbox
	cfg    Config
	http   *http.Client

	configMu sync.Mutex

	mu       sync.Mutex
	ctx      context.Context
	wg       sync.WaitGroup
	streams  map[string]*stream
	sampling bool
}

func consumerName(bucketName, targetID string) string {
	return consumerPrefix + bucketName + "/" + targetID
}

func New(outbox *events.Outbox, cfg Config) (*Service, error) {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = defaultConcurrency
	}
	if cfg.MetricsInterval <= 0 {
		cfg.MetricsInterval = defaultMetricsInterval
	}
	if cfg.HealInterval <= 0 {
		cfg.HealInterval = defaultHealInterval
	}
	if cfg.HealGrace <= 0 {
		cfg.HealGrace = defaultHealGrace
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	s := &Service{outbox: outbox, cfg: cfg, http: newHTTPClient(cfg.Concurrency), streams: map[string]*stream{}}

	if err := sweepPendingDeletes(); err != nil {
		return nil, err
	}

	buckets, err := bucket.ListBuckets()
	if err != nil {
		return nil, fmt.Errorf("list buckets for replication: %w", err)
	}
	for _, info := range buckets.Buckets {
		if !info.HasReplication {
			continue
		}
		if err := s.reconcile(info.Name); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// sweepPendingDeletes drops the pending deletes a crash left behind between a replication change
// and its sweep.
func sweepPendingDeletes() error {
	names, err := bucket.PendingVersionDeleteBuckets()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := object.SweepPendingVersionDeletes(name); err != nil {
			return fmt.Errorf("sweep pending replication deletes of %s: %w", name, err)
		}
	}
	return nil
}

func (s *Service) ConsumerNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	names := make([]string, 0, len(s.streams))
	for name := range s.streams {
		names = append(names, name)
	}
	return names
}

func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ctx = ctx
	for _, st := range s.streams {
		s.launchLocked(st)
	}
}

func (s *Service) Wait() {
	s.wg.Wait()
}

func (s *Service) launchLocked(st *stream) {
	if s.ctx == nil || st.cancel != nil {
		return
	}

	if s.cfg.Observe != nil && !s.sampling {
		s.sampling = true
		s.wg.Go(func() { s.sampleMetrics(s.ctx, s.cfg.MetricsInterval, s.cfg.Observe) })
	}

	ctx, cancel := context.WithCancel(s.ctx)
	st.cancel = cancel
	st.done = make(chan struct{})

	s.wg.Go(func() {
		defer close(st.done)
		st.run(ctx)
	})
}

func (s *Service) configure(bucketName string, cfg bucket.ReplicationConfiguration) error {
	s.configMu.Lock()
	defer s.configMu.Unlock()

	added, err := s.subscribeTargets(bucketName, cfg)
	if err != nil {
		return err
	}

	if err := bucket.PutReplication(bucketName, cfg); err != nil {
		return errors.Join(err, s.dropStreams(added))
	}

	if err := s.reconcileLocked(bucketName); err != nil {
		return err
	}
	return s.resyncExisting(bucketName, cfg, added)
}

func (s *Service) subscribeTargets(bucketName string, cfg bucket.ReplicationConfiguration) ([]*stream, error) {
	var added []*stream
	for _, arn := range cfg.Targets() {
		st, created, err := s.ensureStream(bucketName, arn)
		if err != nil {
			return nil, errors.Join(err, s.dropStreams(added))
		}
		if created {
			added = append(added, st)
		}
	}
	return added, nil
}

func (s *Service) resyncExisting(bucketName string, cfg bucket.ReplicationConfiguration, added []*stream) error {
	for _, st := range added {
		if !cfg.ExistingObjectsFor(st.target.ARN()) {
			continue
		}
		if err := st.startResync(); err != nil {
			return fmt.Errorf("start existing object replication of %s to %s: %w", bucketName, st.target.ARN(), err)
		}
	}
	return nil
}

func (s *Service) reconcile(bucketName string) error {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	return s.reconcileLocked(bucketName)
}

func (s *Service) reconcileLocked(bucketName string) error {
	cfg, err := bucket.GetReplication(bucketName)
	if err != nil && !errors.Is(err, bucket.ErrReplicationNotFound) {
		return err
	}

	wanted := map[string]bool{}
	for _, arn := range cfg.Targets() {
		st, _, err := s.ensureStream(bucketName, arn)
		if err != nil {
			return err
		}
		wanted[st.name] = true
	}

	var stale []*stream
	s.mu.Lock()
	for name, st := range s.streams {
		if st.bucket == bucketName && !wanted[name] {
			stale = append(stale, st)
		}
	}
	for _, st := range s.streams {
		s.launchLocked(st)
	}
	s.mu.Unlock()

	return s.dropStreams(stale)
}

func (s *Service) ensureStream(bucketName, arn string) (*stream, bool, error) {
	target, err := bucket.RemoteTargetByARN(bucketName, arn)
	if err != nil {
		return nil, false, err
	}

	name := consumerName(bucketName, target.ID)

	s.mu.Lock()
	defer s.mu.Unlock()

	if st, ok := s.streams[name]; ok {
		return st, false, nil
	}

	sub, err := s.outbox.Subscribe(name)
	if err != nil {
		return nil, false, fmt.Errorf("subscribe replication of %s to %s: %w", bucketName, arn, err)
	}
	if err := bucket.TrackPendingVersionDeletes(bucketName, target.ID); err != nil {
		return nil, false, fmt.Errorf("count pending deletes of %s to %s: %w", bucketName, arn, err)
	}

	st := newStream(s, name, bucketName, target, sub)
	s.streams[name] = st
	return st, true, nil
}

func (s *Service) dropStreams(streams []*stream) error {
	var errs []error
	for _, st := range streams {
		s.mu.Lock()
		delete(s.streams, st.name)
		s.mu.Unlock()

		st.stop()
		if s.cfg.Forget != nil {
			s.cfg.Forget(st.bucket, st.target.ARN())
		}
		if err := s.outbox.Unsubscribe(st.name); err != nil {
			errs = append(errs, err)
		}
		if err := forgetResync(st.bucket, st.target.ID); err != nil {
			errs = append(errs, err)
		}
		if err := forgetHealCursor(st.bucket, st.target.ID); err != nil {
			errs = append(errs, err)
		}
		if err := bucket.ForgetPendingVersionDeletes(st.bucket, st.target.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) consumerOptions() events.ConsumerOptions {
	return events.ConsumerOptions{
		Concurrency: s.cfg.Concurrency,
		MinBackoff:  s.cfg.MinBackoff,
		MaxBackoff:  s.cfg.MaxBackoff,
		MaxBacklog:  s.cfg.QueueLimit,
		Saturated:   s.cfg.Saturated,
		LaneKey:     func(rec events.Record) string { return rec.Key },
	}
}

func (s *Service) streamsOf(bucketName, targetARN string) []*stream {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []*stream
	for _, st := range s.streams {
		if st.bucket == bucketName && (targetARN == "" || st.target.ARN() == targetARN) {
			out = append(out, st)
		}
	}
	return out
}

func (s *Service) allStreams() []*stream {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]*stream, 0, len(s.streams))
	for _, st := range s.streams {
		out = append(out, st)
	}
	return out
}

func (s *Service) HasStreams() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams) > 0
}

type counters struct {
	completed   atomic.Uint64
	failed      atomic.Uint64
	skippedSSEC atomic.Uint64
	bytesSent   atomic.Uint64
}

type stream struct {
	svc    *Service
	name   string
	bucket string
	target bucket.RemoteTarget
	sub    *events.Subscription

	clientMu sync.Mutex
	client   *s3Client

	cancel context.CancelFunc
	done   chan struct{}

	counters counters

	errMu       sync.Mutex
	lastError   string
	lastErrorAt time.Time

	resync  resyncRunner
	heal    healStats
	retries retryTracker
}

func newStream(svc *Service, name, bucketName string, target bucket.RemoteTarget, sub *events.Subscription) *stream {
	st := &stream{svc: svc, name: name, bucket: bucketName, target: target, sub: sub}
	st.resync.stream = st
	st.retries.limit = svc.cfg.Concurrency
	st.retries.probeEvery = svc.firstBackoff()
	return st
}

func (st *stream) run(ctx context.Context) {
	if err := st.resync.resume(ctx); err != nil {
		log.Warn().Err(err).Str("consumer", st.name).Msg("resume replication resync")
	}
	var healer sync.WaitGroup
	healer.Go(func() { st.healLoop(ctx) })

	events.Consume(ctx, st.sub, st, st.svc.consumerOptions())
	st.resync.wait()
	healer.Wait()
	st.retries.reset()
}

// connect opens the target secret on first use rather than at startup, so an unreachable KMS
// delays replication instead of failing the server.
func (st *stream) connect(ctx context.Context) error {
	st.clientMu.Lock()
	defer st.clientMu.Unlock()

	if st.client != nil {
		return nil
	}

	target, err := bucket.RemoteTargetByARN(st.bucket, st.target.ARN())
	if err != nil {
		return fmt.Errorf("connect %s: %w", st.name, err)
	}
	client, err := clientFor(ctx, st.bucket, target, st.svc.http)
	if err != nil {
		err = fmt.Errorf("connect %s: %w", st.name, err)
		st.recordError(err)
		return err
	}

	st.client = client
	return nil
}

func (st *stream) awaitConnect(ctx context.Context) error {
	for delay := st.svc.firstBackoff(); ; delay = st.svc.nextBackoff(delay) {
		err := st.connect(ctx)
		if err == nil || ctx.Err() != nil {
			return err
		}

		log.Warn().Err(err).Str("consumer", st.name).Msg("replication target not reachable yet, retrying")
		if !sleepContext(ctx, delay) {
			return ctx.Err()
		}
	}
}

func (s *Service) firstBackoff() time.Duration {
	if s.cfg.MinBackoff > 0 {
		return s.cfg.MinBackoff
	}
	return time.Second
}

func (s *Service) nextBackoff(delay time.Duration) time.Duration {
	ceiling := s.cfg.MaxBackoff
	if ceiling <= 0 {
		ceiling = 5 * time.Minute
	}
	return min(2*delay, max(ceiling, delay))
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (st *stream) conn() *s3Client {
	st.clientMu.Lock()
	defer st.clientMu.Unlock()
	return st.client
}

func (st *stream) stop() {
	if st.cancel == nil {
		return
	}
	st.cancel()
	<-st.done
}

func (st *stream) recordError(err error) {
	st.errMu.Lock()
	defer st.errMu.Unlock()
	st.lastError = err.Error()
	st.lastErrorAt = time.Now()
}

func (st *stream) startResync() error {
	return st.resync.request()
}

var active atomic.Pointer[Service]

func Install(s *Service) {
	active.Store(s)
}

func Active() *Service {
	return active.Load()
}
