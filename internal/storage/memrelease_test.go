package storage

import (
	"context"
	"testing"
	"time"
)

func TestIdleMemoryReleaseDecision(t *testing.T) {
	now := time.Unix(1_000_000, 0)

	tests := []struct {
		name     string
		active   int64
		busy     bool
		finished time.Time
		want     bool
	}{
		{name: "idle after activity", busy: true, finished: now.Add(-memoryReleaseIdle), want: true},
		{name: "request still running", active: 1, busy: true, finished: now.Add(-time.Minute)},
		{name: "nothing happened since last release", finished: now.Add(-time.Minute)},
		{name: "finished too recently", busy: true, finished: now.Add(-memoryReleaseIdle / 2)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := &activityTracker{}
			tracker.active.Store(tc.active)
			tracker.busy.Store(tc.busy)
			tracker.lastFinishNanos.Store(tc.finished.UnixNano())

			if got := tracker.shouldRelease(now); got != tc.want {
				t.Fatalf("shouldRelease=%v want %v", got, tc.want)
			}
		})
	}
}

func TestActivityTrackerAccountsFinishedWork(t *testing.T) {
	tracker := &activityTracker{}

	finished := tracker.begin()
	if tracker.active.Load() != 1 {
		t.Fatalf("active=%d want 1", tracker.active.Load())
	}
	if tracker.shouldRelease(time.Now().Add(time.Hour)) {
		t.Fatal("release allowed while work is in flight")
	}

	finished()
	if tracker.active.Load() != 0 {
		t.Fatalf("active=%d want 0", tracker.active.Load())
	}
	if !tracker.busy.Load() {
		t.Fatal("finished work not recorded as activity")
	}
	if tracker.lastFinishNanos.Load() == 0 {
		t.Fatal("finish time not recorded")
	}
}

func TestIdleMemoryReleaseLoopWakesOnActivity(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	serverActivity.busy.Store(false)
	go StartIdleMemoryRelease(ctx, done)
	t.Cleanup(func() {
		cancel()
		<-done
	})

	tests := []struct {
		name string
	}{
		{name: "first activity after start"},
		{name: "activity after a release"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			BeginActivity()()

			deadline := time.Now().Add(5 * memoryReleaseIdle)
			for serverActivity.busy.Load() {
				if time.Now().After(deadline) {
					t.Fatal("idle memory was not released after activity")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
