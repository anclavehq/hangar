package replication

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/phuslu/log"

	"github.com/sowahq/hangar/internal/service/bucket"
)

type ResyncStatus struct {
	Running    bool       `json:"running"`
	Scanned    uint64     `json:"scanned"`
	Sent       uint64     `json:"sent"`
	Failed     uint64     `json:"failed"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type TargetStatus struct {
	Bucket               string        `json:"bucket"`
	Target               string        `json:"target"`
	Backlog              uint64        `json:"backlog"`
	PendingDeletes       uint64        `json:"pending_deletes"`
	OldestPendingSeconds float64       `json:"oldest_pending_seconds"`
	Completed            uint64        `json:"completed"`
	Failed               uint64        `json:"failed"`
	SkippedSSEC          uint64        `json:"skipped_ssec"`
	BytesSent            uint64        `json:"bytes_sent"`
	LastError            string        `json:"last_error,omitempty"`
	LastErrorAt          *time.Time    `json:"last_error_at,omitempty"`
	Resync               *ResyncStatus `json:"resync,omitempty"`
	Heal                 HealStatus    `json:"heal"`
}

func (s *Service) Status(bucketName string) ([]TargetStatus, error) {
	var streams []*stream
	if bucketName == "" {
		streams = s.allStreams()
	} else {
		streams = s.streamsOf(bucketName, "")
	}

	out := make([]TargetStatus, 0, len(streams))
	now := time.Now()
	for _, st := range streams {
		ts, err := st.status(now)
		if err != nil {
			return nil, err
		}
		out = append(out, ts)
	}

	slices.SortFunc(out, func(a, b TargetStatus) int {
		if c := strings.Compare(a.Bucket, b.Bucket); c != 0 {
			return c
		}
		return strings.Compare(a.Target, b.Target)
	})
	return out, nil
}

func (st *stream) status(now time.Time) (TargetStatus, error) {
	cs, err := st.sub.Status()
	if err != nil {
		return TargetStatus{}, fmt.Errorf("status of %s: %w", st.name, err)
	}

	ts := TargetStatus{
		Bucket:      st.bucket,
		Target:      st.target.ARN(),
		Backlog:     cs.Backlog,
		Completed:   st.counters.completed.Load(),
		Failed:      st.counters.failed.Load(),
		SkippedSSEC: st.counters.skippedSSEC.Load(),
		BytesSent:   st.counters.bytesSent.Load(),
		Heal:        st.heal.status(),
	}
	if !cs.OldestPending.IsZero() {
		ts.OldestPendingSeconds = max(now.Sub(cs.OldestPending).Seconds(), 0)
	}

	st.errMu.Lock()
	if st.lastError != "" {
		at := st.lastErrorAt.UTC()
		ts.LastError = st.lastError
		ts.LastErrorAt = &at
	}
	st.errMu.Unlock()

	if ts.PendingDeletes, err = bucket.CountPendingVersionDeletes(st.bucket, st.target.ID); err != nil {
		return TargetStatus{}, fmt.Errorf("status of %s: %w", st.name, err)
	}

	state, ok, err := resyncStateOf(st.bucket, st.target.ID)
	if err != nil {
		return TargetStatus{}, err
	}
	if ok {
		ts.Resync = &ResyncStatus{
			Running:   !state.Done,
			Scanned:   state.Scanned,
			Sent:      state.Sent,
			Failed:    state.Failed,
			StartedAt: time.UnixMilli(state.StartedAt).UTC(),
		}
		if state.FinishedAt > 0 {
			finished := time.UnixMilli(state.FinishedAt).UTC()
			ts.Resync.FinishedAt = &finished
		}
	}
	return ts, nil
}

func (s *Service) sampleMetrics(ctx context.Context, interval time.Duration, observe func(TargetStatus)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		statuses, err := s.Status("")
		if err != nil {
			log.Warn().Err(err).Msg("sample replication status")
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
