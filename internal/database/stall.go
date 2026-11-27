package database

import (
	"sync"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"
)

const backgroundErrorLogInterval = 10 * time.Second

type WriteStallStats struct {
	Count   int64
	Total   time.Duration
	Longest time.Duration
}

type writeStallMonitor struct {
	logger *log.Logger
	now    func() time.Time

	mu      sync.Mutex
	started time.Time
	reason  string
	stats   WriteStallStats

	lastErrorLog     time.Time
	suppressedErrors int64
}

func newWriteStallMonitor() *writeStallMonitor {
	return &writeStallMonitor{logger: &log.DefaultLogger, now: time.Now}
}

func (m *writeStallMonitor) eventListener() pebble.EventListener {
	return pebble.EventListener{
		WriteStallBegin: m.begin,
		WriteStallEnd:   m.end,
		BackgroundError: m.backgroundError,
	}
}

func (m *writeStallMonitor) begin(info pebble.WriteStallBeginInfo) {
	m.mu.Lock()
	m.started = m.now()
	m.reason = info.Reason
	m.mu.Unlock()

	m.logger.Warn().Str("reason", info.Reason).Msg("Pebble write stall started.")
}

func (m *writeStallMonitor) end() {
	m.mu.Lock()
	if m.started.IsZero() {
		m.mu.Unlock()
		return
	}

	duration := m.now().Sub(m.started)
	reason := m.reason
	m.started = time.Time{}
	m.stats.Count++
	m.stats.Total += duration
	m.stats.Longest = max(m.stats.Longest, duration)
	m.mu.Unlock()

	m.logger.Warn().Str("reason", reason).Dur("duration", duration).Msg("Pebble write stall ended.")
}

func (m *writeStallMonitor) backgroundError(err error) {
	m.mu.Lock()
	now := m.now()
	if !m.lastErrorLog.IsZero() && now.Sub(m.lastErrorLog) < backgroundErrorLogInterval {
		m.suppressedErrors++
		m.mu.Unlock()
		return
	}

	suppressed := m.suppressedErrors
	m.suppressedErrors = 0
	m.lastErrorLog = now
	m.mu.Unlock()

	m.logger.Error().Err(err).Int64("suppressed", suppressed).Msg("Pebble background flush or compaction failed.")
}

func (m *writeStallMonitor) snapshot() WriteStallStats {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.stats
}
