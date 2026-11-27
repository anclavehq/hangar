package root

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/phuslu/log"
)

type backgroundJobs struct {
	wg sync.WaitGroup
}

func (j *backgroundJobs) Go(run func()) {
	j.wg.Add(1)
	go func() {
		defer j.wg.Done()
		run()
	}()
}

func (j *backgroundJobs) Schedule(ctx context.Context, run func(context.Context, chan<- struct{})) {
	j.Go(func() { run(ctx, make(chan struct{})) })
}

func (j *backgroundJobs) Wait(ctx context.Context) error {
	return waitWithin(ctx, j.wg.Wait)
}

func waitWithin(ctx context.Context, block func()) error {
	done := make(chan struct{})
	go func() {
		block()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type namedStop struct {
	name string
	stop func(context.Context) error
}

func stopConcurrently(ctx context.Context, stops []namedStop) func(context.Context) error {
	results := make(chan error, len(stops))
	for _, s := range stops {
		go func() {
			if err := s.stop(ctx); err != nil {
				results <- fmt.Errorf("%s: %w", s.name, err)
				return
			}
			results <- nil
		}()
	}

	return func(waitCtx context.Context) error {
		var errs []error
		for range stops {
			select {
			case err := <-results:
				errs = append(errs, err)
			case <-waitCtx.Done():
				return waitCtx.Err()
			}
		}
		return errors.Join(errs...)
	}
}

type shutdownStep struct {
	name string
	run  func(context.Context) error
}

func drainThenClose(ctx context.Context, steps []shutdownStep, closeStores func() error) error {
	var drainErrs []error
	for _, step := range steps {
		if err := step.run(ctx); err != nil {
			drainErrs = append(drainErrs, fmt.Errorf("%s: %w", step.name, err))
		}
	}

	if len(drainErrs) > 0 {
		return fmt.Errorf("shutdown did not drain, database left open for crash recovery: %w", errors.Join(drainErrs...))
	}

	return closeStores()
}

func exitOnSecondSignal(signals <-chan os.Signal, done <-chan struct{}, exit func(int)) {
	select {
	case sig := <-signals:
		log.Warn().Str("signal", sig.String()).Msg("Second shutdown signal received, exiting immediately")
		exit(1)
	case <-done:
	}
}

type cleanupStack []func()

func (s *cleanupStack) push(fn func()) {
	*s = append(*s, fn)
}

func (s cleanupStack) run() {
	for i := len(s) - 1; i >= 0; i-- {
		s[i]()
	}
}
