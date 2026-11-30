package lifecycle

import (
	"context"
	"errors"
	"testing"
)

func TestRunnerRunsInTheBackground(t *testing.T) {
	release := make(chan struct{})
	r := newRunner(context.Background(), func(context.Context) (*Stats, error) {
		<-release
		return &Stats{BucketsScanned: 2, ObjectsExpired: 3}, nil
	})

	started, err := r.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if started.State != RunRunning || started.StartedAt == nil {
		t.Fatalf("started status=%+v want running with a start time", started)
	}

	if _, err := r.Start(); !errors.Is(err, ErrRunInProgress) {
		t.Fatalf("concurrent Start err=%v want %v", err, ErrRunInProgress)
	}

	close(release)
	r.Wait()

	done := r.Status()
	if done.State != RunSucceeded || done.FinishedAt == nil || done.Stats.ObjectsExpired != 3 || done.LastError != "" {
		t.Fatalf("finished status=%+v want succeeded with stats", done)
	}

	if _, err := r.Start(); err != nil {
		t.Fatalf("Start after completion: %v", err)
	}
	r.Wait()
}

func TestRunnerRecordsFailure(t *testing.T) {
	r := newRunner(context.Background(), func(context.Context) (*Stats, error) {
		return &Stats{BucketsScanned: 1}, errors.New("list buckets: disk gone")
	})

	if _, err := r.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	r.Wait()

	got := r.Status()
	if got.State != RunFailed || got.LastError != "list buckets: disk gone" || got.Stats.BucketsScanned != 1 {
		t.Fatalf("status=%+v want failed with the error and partial stats", got)
	}
}

func TestRunnerUsesTheServerLifetime(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runCtx := make(chan context.Context, 1)
	r := newRunner(ctx, func(c context.Context) (*Stats, error) {
		runCtx <- c
		<-c.Done()
		return &Stats{}, c.Err()
	})

	if _, err := r.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := <-runCtx; got != ctx {
		t.Fatal("run does not use the server lifetime context")
	}

	cancel()
	r.Wait()

	if _, err := r.Start(); !errors.Is(err, ErrRunnerStopped) {
		t.Fatalf("Start after shutdown err=%v want %v", err, ErrRunnerStopped)
	}
}
