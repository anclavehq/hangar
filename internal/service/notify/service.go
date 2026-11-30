package notify

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/events"
)

const consumerPrefix = "notify:"

type Config struct {
	Webhooks    []config.NotifyWebhook
	Concurrency int
	Region      string
	Saturated   func() bool
	MinBackoff  time.Duration
}

type Service struct {
	consumers []targetConsumer
	byID      map[string]*webhookTarget
}

type targetConsumer struct {
	target *webhookTarget
	sub    *events.Subscription
	opts   events.ConsumerOptions
}

type TargetStatus struct {
	ID                   string     `json:"id"`
	Backlog              uint64     `json:"backlog"`
	OldestPendingSeconds float64    `json:"oldest_pending_seconds"`
	Delivered            uint64     `json:"delivered"`
	Dropped              uint64     `json:"dropped"`
	LastError            string     `json:"last_error,omitempty"`
	LastErrorAt          *time.Time `json:"last_error_at,omitempty"`
}

func New(outbox *events.Outbox, cfg Config) (*Service, error) {
	s := &Service{byID: map[string]*webhookTarget{}}
	if len(cfg.Webhooks) == 0 {
		return s, nil
	}

	client := newHTTPClient(cfg.Concurrency)
	for _, hook := range cfg.Webhooks {
		target := &webhookTarget{id: hook.ID, endpoint: hook.Endpoint, authToken: hook.AuthToken, region: cfg.Region, client: client}

		sub, err := outbox.Subscribe(consumerPrefix + hook.ID)
		if err != nil {
			return nil, fmt.Errorf("subscribe webhook %s to the event outbox: %w", hook.ID, err)
		}

		s.consumers = append(s.consumers, targetConsumer{
			target: target,
			sub:    sub,
			opts: events.ConsumerOptions{
				Concurrency: cfg.Concurrency,
				MaxBacklog:  uint64(hook.QueueLimit),
				MinBackoff:  cfg.MinBackoff,
				Saturated:   cfg.Saturated,
			},
		})
		s.byID[hook.ID] = target
	}
	return s, nil
}

func (s *Service) ConsumerNames() []string {
	names := make([]string, 0, len(s.consumers))
	for _, c := range s.consumers {
		names = append(names, c.sub.Name())
	}
	return names
}

func (s *Service) HasTargets() bool {
	return len(s.consumers) > 0
}

func (s *Service) HasTarget(id string) bool {
	_, ok := s.byID[id]
	return ok
}

func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, c := range s.consumers {
		wg.Go(func() { events.Consume(ctx, c.sub, c.target, c.opts) })
	}
	wg.Wait()
}

func (s *Service) Status() ([]TargetStatus, error) {
	out := make([]TargetStatus, 0, len(s.consumers))
	now := time.Now()

	for _, c := range s.consumers {
		st, err := c.sub.Status()
		if err != nil {
			return nil, fmt.Errorf("status of webhook %s: %w", c.target.id, err)
		}

		ts := TargetStatus{ID: c.target.id, Backlog: st.Backlog, Delivered: st.Delivered, Dropped: st.Dropped, LastError: st.LastError}
		if !st.OldestPending.IsZero() {
			ts.OldestPendingSeconds = max(now.Sub(st.OldestPending).Seconds(), 0)
		}
		if !st.LastErrorAt.IsZero() {
			at := st.LastErrorAt.UTC()
			ts.LastErrorAt = &at
		}
		out = append(out, ts)
	}
	return out, nil
}

func (s *Service) SampleMetrics(ctx context.Context, interval time.Duration, observe func(TargetStatus)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		statuses, err := s.Status()
		if err != nil {
			log.Warn().Err(err).Msg("sample event notification status")
		}
		for _, st := range statuses {
			observe(st)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

var active atomic.Pointer[Service]

func Install(s *Service) {
	active.Store(s)
}

func Active() *Service {
	return active.Load()
}

func TargetExists(id string) bool {
	s := Active()
	return s != nil && s.HasTarget(id)
}
