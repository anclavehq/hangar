package events

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/phuslu/log"
)

var (
	ErrSkip = errors.New("event not relevant to this consumer")
	ErrDrop = errors.New("event rejected by the consumer target")
)

type Handler interface {
	Deliver(ctx context.Context, rec Record) error
}

type HandlerFunc func(ctx context.Context, rec Record) error

func (f HandlerFunc) Deliver(ctx context.Context, rec Record) error {
	return f(ctx, rec)
}

type ConsumerOptions struct {
	BatchSize   int
	Concurrency int
	MaxBacklog  uint64
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	Saturated   func() bool
	LaneKey     func(Record) string
}

const (
	defaultBatchSize   = 128
	defaultConcurrency = 4
	defaultMinBackoff  = time.Second
	defaultMaxBackoff  = 5 * time.Minute
)

func (o ConsumerOptions) withDefaults() ConsumerOptions {
	if o.BatchSize <= 0 {
		o.BatchSize = defaultBatchSize
	}
	if o.Concurrency <= 0 {
		o.Concurrency = defaultConcurrency
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = defaultMinBackoff
	}
	if o.MaxBackoff < o.MinBackoff {
		o.MaxBackoff = max(defaultMaxBackoff, o.MinBackoff)
	}
	if o.LaneKey == nil {
		o.LaneKey = bucketLane
	}
	return o
}

func bucketLane(rec Record) string {
	return rec.Bucket
}

func (o ConsumerOptions) backoff(attempt int) time.Duration {
	delay := o.MinBackoff
	for range attempt {
		delay *= 2
		if delay >= o.MaxBackoff {
			return o.MaxBackoff
		}
	}
	return delay
}

func Consume(ctx context.Context, sub *Subscription, h Handler, opts ConsumerOptions) {
	opts = opts.withDefaults()

	for attempt := 0; ctx.Err() == nil; {
		if err := consumeBatch(ctx, sub, h, opts); err != nil {
			if ctx.Err() != nil {
				return
			}
			sub.recordFailure(err)
			log.Warn().Err(err).Str("consumer", sub.name).Msg("event outbox consumer failed, retrying")
			if !sleep(ctx, opts.backoff(attempt)) {
				return
			}
			attempt++
			continue
		}
		attempt = 0
	}
}

func consumeBatch(ctx context.Context, sub *Subscription, h Handler, opts ConsumerOptions) error {
	if !waitWhileSaturated(ctx, opts) {
		return ctx.Err()
	}

	if err := enforceMaxBacklog(sub, opts); err != nil {
		return err
	}

	records, err := sub.Next(ctx, opts.BatchSize)
	if err != nil {
		return err
	}

	last := records[len(records)-1].Sequence
	if err := deliverInLanes(ctx, sub, h, opts, records); err != nil {
		sub.releaseClaims(last)
		return err
	}
	if err := sub.Ack(last); err != nil {
		return err
	}
	sub.releaseClaims(last)
	return nil
}

func enforceMaxBacklog(sub *Subscription, opts ConsumerOptions) error {
	if opts.MaxBacklog == 0 {
		return nil
	}

	dropped, err := sub.trimBacklog(opts.MaxBacklog)
	if err != nil {
		return err
	}
	if dropped > 0 {
		log.Warn().Str("consumer", sub.name).Uint64("dropped", dropped).Msg("event backlog over its limit, oldest events dropped")
	}
	return nil
}

func waitWhileSaturated(ctx context.Context, opts ConsumerOptions) bool {
	for attempt := 0; opts.Saturated != nil && opts.Saturated(); attempt++ {
		if !sleep(ctx, opts.backoff(attempt)) {
			return false
		}
	}
	return ctx.Err() == nil
}

func deliverInLanes(ctx context.Context, sub *Subscription, h Handler, opts ConsumerOptions, records []Record) error {
	lanes := map[string][]Record{}
	var order []string
	for _, rec := range records {
		key := opts.LaneKey(rec)
		if _, ok := lanes[key]; !ok {
			order = append(order, key)
		}
		lanes[key] = append(lanes[key], rec)
	}

	slots := make(chan struct{}, opts.Concurrency)
	var wg sync.WaitGroup
	for _, key := range order {
		lane := lanes[key]
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			deliverLane(ctx, sub, h, opts, lane)
		})
	}
	wg.Wait()

	return ctx.Err()
}

func deliverLane(ctx context.Context, sub *Subscription, h Handler, opts ConsumerOptions, lane []Record) {
	for _, rec := range lane {
		if !sub.claim(rec.Sequence) {
			continue
		}
		if !deliverWithRetry(ctx, sub, h, opts, rec) {
			return
		}
	}
}

func deliverWithRetry(ctx context.Context, sub *Subscription, h Handler, opts ConsumerOptions, rec Record) bool {
	for attempt := 0; ; attempt++ {
		err := h.Deliver(ctx, rec)
		switch {
		case err == nil:
			sub.recordSuccess()
			return true
		case errors.Is(err, ErrSkip):
			return true
		case errors.Is(err, ErrDrop):
			sub.recordDrop(err)
			log.Warn().Err(err).Str("consumer", sub.name).Uint64("seq", rec.Sequence).Str("bucket", rec.Bucket).Msg("event rejected by its target, dropped")
			return true
		case errors.Is(err, context.Canceled) && ctx.Err() != nil:
			return false
		}

		sub.recordFailure(err)
		log.Warn().Err(err).Str("consumer", sub.name).Uint64("seq", rec.Sequence).Str("bucket", rec.Bucket).Msg("event delivery failed, retrying")
		if !sleep(ctx, opts.backoff(attempt)) {
			return false
		}

		if err := enforceMaxBacklog(sub, opts); err != nil {
			log.Warn().Err(err).Str("consumer", sub.name).Msg("enforce event backlog limit")
		}
		if sub.passed(rec.Sequence) {
			sub.recordAbandoned()
			return true
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
