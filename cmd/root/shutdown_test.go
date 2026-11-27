package root

import (
	"context"
	"errors"
	"net"
	nethttp "net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
)

type shutdownRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *shutdownRecorder) add(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *shutdownRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func startBlockingServer(t *testing.T, release <-chan struct{}, rec *shutdownRecorder) (*fiber.App, string, <-chan struct{}) {
	t.Helper()

	entered := make(chan struct{})
	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Get("/slow", func(c *fiber.Ctx) error {
		close(entered)
		<-release
		rec.add("handler finished")
		return c.SendString("ok")
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = app.Listener(ln) }()

	return app, "http://" + ln.Addr().String() + "/slow", entered
}

func TestDrainThenCloseWaitsForInFlightWork(t *testing.T) {
	tests := []struct {
		name           string
		deadline       time.Duration
		releaseHandler time.Duration
		jobIgnoresStop bool
		wantClosed     bool
		wantEvents     []string
	}{
		{
			name:           "request and scheduler finish before the deadline",
			deadline:       5 * time.Second,
			releaseHandler: 150 * time.Millisecond,
			wantClosed:     true,
			wantEvents:     []string{"handler finished", "job finished", "stores closed"},
		},
		{
			name:           "request outlives the deadline",
			deadline:       200 * time.Millisecond,
			releaseHandler: 2 * time.Second,
			wantClosed:     false,
			wantEvents:     nil,
		},
		{
			name:           "scheduler outlives the deadline",
			deadline:       300 * time.Millisecond,
			releaseHandler: 50 * time.Millisecond,
			jobIgnoresStop: true,
			wantClosed:     false,
			wantEvents:     []string{"handler finished"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &shutdownRecorder{}
			release := make(chan struct{})
			jobRelease := make(chan struct{})
			t.Cleanup(func() {
				close(jobRelease)
			})

			app, url, entered := startBlockingServer(t, release, rec)

			requestDone := make(chan error, 1)
			go func() {
				resp, err := nethttp.Get(url)
				if err == nil {
					_ = resp.Body.Close()
				}
				requestDone <- err
			}()
			<-entered

			jobCtx, cancelJobs := context.WithCancel(context.Background())
			defer cancelJobs()

			var jobs backgroundJobs
			jobs.Go(func() {
				if tt.jobIgnoresStop {
					<-jobRelease
					return
				}
				<-jobCtx.Done()
				time.Sleep(50 * time.Millisecond)
				rec.add("job finished")
			})

			go func() {
				time.Sleep(tt.releaseHandler)
				close(release)
			}()

			ctx, cancel := context.WithTimeout(context.Background(), tt.deadline)
			defer cancel()

			var closed atomic.Bool
			err := drainThenClose(ctx, []shutdownStep{
				{name: "listeners", run: stopConcurrently(ctx, []namedStop{{name: "test server", stop: app.ShutdownWithContext}})},
				{name: "background jobs", run: func(stepCtx context.Context) error {
					cancelJobs()
					return jobs.Wait(stepCtx)
				}},
			}, func() error {
				closed.Store(true)
				rec.add("stores closed")
				return nil
			})

			if tt.wantClosed && err != nil {
				t.Fatalf("drainThenClose: %v", err)
			}
			if !tt.wantClosed && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("drainThenClose err=%v, want deadline exceeded", err)
			}
			if closed.Load() != tt.wantClosed {
				t.Fatalf("stores closed=%v, want %v", closed.Load(), tt.wantClosed)
			}
			if got := rec.snapshot(); !slices.Equal(got, tt.wantEvents) {
				t.Fatalf("events=%v, want %v", got, tt.wantEvents)
			}

			if tt.wantClosed {
				if err := <-requestDone; err != nil {
					t.Fatalf("in-flight request failed: %v", err)
				}
			}
		})
	}
}

func TestStopConcurrentlyRunsStopsInParallel(t *testing.T) {
	tests := []struct {
		name  string
		stops int
		each  time.Duration
	}{
		{name: "three slow servers", stops: 3, each: 200 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stops := make([]namedStop, tt.stops)
			for i := range stops {
				stops[i] = namedStop{name: "server", stop: func(context.Context) error {
					time.Sleep(tt.each)
					return nil
				}}
			}

			started := time.Now()
			wait := stopConcurrently(context.Background(), stops)
			if err := wait(context.Background()); err != nil {
				t.Fatalf("wait: %v", err)
			}

			if elapsed := time.Since(started); elapsed >= time.Duration(tt.stops)*tt.each {
				t.Fatalf("stops took %v, want parallel execution under %v", elapsed, time.Duration(tt.stops)*tt.each)
			}
		})
	}
}

func TestExitOnSecondSignal(t *testing.T) {
	tests := []struct {
		name     string
		signal   bool
		wantExit int
	}{
		{name: "second signal exits immediately", signal: true, wantExit: 1},
		{name: "finished shutdown does not exit", signal: false, wantExit: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signals := make(chan os.Signal, 1)
			done := make(chan struct{})
			exitCode := make(chan int, 1)

			finished := make(chan struct{})
			go func() {
				exitOnSecondSignal(signals, done, func(code int) { exitCode <- code })
				close(finished)
			}()

			if tt.signal {
				signals <- syscall.SIGTERM
			} else {
				close(done)
			}
			<-finished

			got := -1
			select {
			case got = <-exitCode:
			default:
			}
			if got != tt.wantExit {
				t.Fatalf("exit code=%d, want %d", got, tt.wantExit)
			}
		})
	}
}

func TestCleanupStackRunsInReverseOrder(t *testing.T) {
	tests := []struct {
		name  string
		steps []string
		want  []string
	}{
		{name: "empty", steps: nil, want: nil},
		{name: "database then audit then cluster", steps: []string{"database", "audit", "cluster"}, want: []string{"cluster", "audit", "database"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			var stack cleanupStack
			for _, step := range tt.steps {
				stack.push(func() { got = append(got, step) })
			}

			stack.run()

			if !slices.Equal(got, tt.want) {
				t.Fatalf("cleanup order=%v, want %v", got, tt.want)
			}
		})
	}
}
