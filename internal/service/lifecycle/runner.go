package lifecycle

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
)

var (
	ErrRunInProgress = errors.New("a lifecycle run is already in progress")
	ErrRunnerStopped = errors.New("lifecycle runs are not accepted while the server is not running")

	ErrScheduledRunInProgress = errors.New("the scheduled lifecycle pass is running: start a manual run once it finishes")
)

type RunState string

const (
	RunIdle      RunState = "idle"
	RunRunning   RunState = "running"
	RunSucceeded RunState = "succeeded"
	RunFailed    RunState = "failed"
)

type RunStatus struct {
	State      RunState   `json:"state"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Stats      Stats      `json:"stats"`
	LastError  string     `json:"last_error,omitempty"`
}

type Runner struct {
	ctx context.Context
	run func(context.Context) (*Stats, error)
	wg  sync.WaitGroup

	mu     sync.Mutex
	status RunStatus
}

var (
	activeRunnerMu sync.RWMutex
	activeRunner   *Runner
)

// passRunning is held by the lifecycle pass in progress, manual or scheduled, so two passes never
// expire the same objects at the same time.
var passRunning atomic.Bool

func StartRunner(ctx context.Context) *Runner {
	r := newRunner(ctx, Run)

	activeRunnerMu.Lock()
	activeRunner = r
	activeRunnerMu.Unlock()

	return r
}

func newRunner(ctx context.Context, run func(context.Context) (*Stats, error)) *Runner {
	return &Runner{ctx: ctx, run: run, status: RunStatus{State: RunIdle}}
}

func StartRun() (RunStatus, error) {
	r, err := runner()
	if err != nil {
		return RunStatus{}, err
	}
	return r.Start()
}

func CurrentRun() (RunStatus, error) {
	r, err := runner()
	if err != nil {
		return RunStatus{}, err
	}
	return r.Status(), nil
}

func runner() (*Runner, error) {
	activeRunnerMu.RLock()
	defer activeRunnerMu.RUnlock()

	if activeRunner == nil {
		return nil, ErrRunnerStopped
	}
	return activeRunner, nil
}

func (r *Runner) Start() (RunStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.ctx.Err() != nil {
		return RunStatus{}, ErrRunnerStopped
	}
	if r.status.State == RunRunning {
		return r.status, ErrRunInProgress
	}
	if !passRunning.CompareAndSwap(false, true) {
		return r.status, ErrScheduledRunInProgress
	}

	startedAt := time.Now().UTC()
	r.status = RunStatus{State: RunRunning, StartedAt: &startedAt}

	r.wg.Add(1)
	go r.execute()

	return r.status, nil
}

func (r *Runner) execute() {
	defer r.wg.Done()

	stats, err := r.run(r.ctx)
	passRunning.Store(false)
	finishedAt := time.Now().UTC()

	r.mu.Lock()
	defer r.mu.Unlock()

	r.status.FinishedAt = &finishedAt
	if stats != nil {
		r.status.Stats = *stats
	}

	if err != nil {
		r.status.State = RunFailed
		r.status.LastError = err.Error()
		log.Error().Err(err).Msg("Manual lifecycle run failed")
		return
	}

	r.status.State = RunSucceeded
	log.Info().Int("expired", r.status.Stats.ObjectsExpired).Int("aborted_mpu", r.status.Stats.MultipartsAborted).Msg("Manual lifecycle run completed")
}

func (r *Runner) Status() RunStatus {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.status
}

func (r *Runner) Wait() {
	r.wg.Wait()
}
