package sse

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/phuslu/log"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Split(strings.TrimSpace(b.buf.String()), "\n")
}

type unreachableBackend struct {
	LocalBackend
	cause error
}

func (b unreachableBackend) Name() string { return "unreachable" }

func (b unreachableBackend) GenerateDataKey(context.Context, string, []byte) (DataKey, error) {
	return DataKey{}, b.cause
}

func TestKMSFailuresAreLoggedOncePerInterval(t *testing.T) {
	tests := []struct {
		name    string
		cause   error
		wantMsg string
	}{
		{name: "backend down", cause: fmt.Errorf("%w: status 503: sealed", ErrKMSUnavailable), wantMsg: "kms backend unreachable"},
		{name: "credentials refused", cause: fmt.Errorf("%w: %w: status 403: denied", ErrKMSUnavailable, ErrKMSPermissionDenied), wantMsg: "kms backend rejected the configured credentials"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &syncBuffer{}
			previous := log.DefaultLogger.Writer
			log.DefaultLogger.Writer = &log.IOWriter{Writer: out}
			t.Cleanup(func() { log.DefaultLogger.Writer = previous })

			lastKMSFailureLog.Store(0)
			suppressedKMSErrors.Store(0)
			Install(unreachableBackend{cause: tt.cause})
			t.Cleanup(func() { Install(nil) })

			for range 3 {
				if _, _, err := GenerateDataKey(context.Background(), "app", nil); err == nil {
					t.Fatal("generate succeeded on an unreachable backend")
				}
			}

			lines := out.lines()
			if len(lines) != 1 {
				t.Fatalf("logged %d lines want 1: %v", len(lines), lines)
			}
			for _, want := range []string{tt.wantMsg, `"backend":"unreachable"`, `"operation":"generate data key"`, `"kms_key_id":"app"`} {
				if !strings.Contains(lines[0], want) {
					t.Fatalf("log line %s misses %s", lines[0], want)
				}
			}
			if suppressedKMSErrors.Load() != 2 {
				t.Fatalf("suppressed=%d want 2", suppressedKMSErrors.Load())
			}
		})
	}
}
