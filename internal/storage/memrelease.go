package storage

import (
	"context"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
)

const memoryReleaseIdle = time.Second

type activityTracker struct {
	active          atomic.Int64
	busy            atomic.Bool
	lastFinishNanos atomic.Int64
}

var (
	serverActivity = &activityTracker{}
	writeActivity  = &activityTracker{}
)

const writeIdlePoll = 50 * time.Millisecond

func BeginActivity() func() {
	return serverActivity.begin()
}

func (t *activityTracker) begin() func() {
	t.active.Add(1)
	return func() {
		t.lastFinishNanos.Store(time.Now().UnixNano())
		t.busy.Store(true)
		t.active.Add(-1)
	}
}

func WritesActive() bool {
	return writeActivity.active.Load() > 0
}

func WaitForWriteIdle(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !WritesActive() {
		return nil
	}

	ticker := time.NewTicker(writeIdlePoll)
	defer ticker.Stop()

	for WritesActive() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

func (t *activityTracker) shouldRelease(now time.Time) bool {
	if t.active.Load() > 0 || !t.busy.Load() {
		return false
	}
	return now.Sub(time.Unix(0, t.lastFinishNanos.Load())) >= memoryReleaseIdle
}

func StartIdleMemoryRelease(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	ticker := time.NewTicker(memoryReleaseIdle)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if !serverActivity.shouldRelease(now) {
				continue
			}
			serverActivity.busy.Store(false)
			releaseIdleMemory()
		}
	}
}

func releaseIdleMemory() {
	if err := activeIngestBuffers().drain(); err != nil {
		log.Warn().Err(err).Msg("Failed to release idle ingest buffer pages.")
	}
	runtime.GC()
	debug.FreeOSMemory()
}
