package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestRecordRecoversAfterReopenFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	path := setup(t, Options{Path: filepath.Join(dir, "audit.log"), MaxSizeBytes: 300})

	Record(Event{ActorType: ActorTypeSystem, Action: "before", Target: strings.Repeat("x", 200)})

	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove log dir: %v", err)
	}

	Record(Event{ActorType: ActorTypeSystem, Action: "lost", Target: strings.Repeat("y", 200)})

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("recreate log dir: %v", err)
	}

	Record(Event{ActorType: ActorTypeSystem, Action: "after"})

	got, err := Tail(10)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if len(got) != 1 || got[0].Action != "after" {
		t.Fatalf("events in %s = %+v, want the single post-recovery event", path, got)
	}
}

func TestTailAcrossBlocks(t *testing.T) {
	tests := []struct {
		name      string
		events    int
		targetLen int
		limit     int
	}{
		{name: "small lines", events: 5000, targetLen: 10, limit: 7},
		{name: "lines larger than a block", events: 20, targetLen: tailBlockSize + 100, limit: 3},
		{name: "limit above event count", events: 4, targetLen: 10, limit: 50},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := setup(t, Options{MaxSizeBytes: 1 << 30})

			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			enc := json.NewEncoder(file)
			for i := range tc.events {
				if err := enc.Encode(Event{ActorType: ActorTypeAdmin, Action: fmt.Sprintf("ev-%d", i), Target: strings.Repeat("t", tc.targetLen)}); err != nil {
					t.Fatalf("seed event %d: %v", i, err)
				}
			}
			if err := file.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}

			got, err := Tail(tc.limit)
			if err != nil {
				t.Fatalf("Tail: %v", err)
			}

			want := min(tc.limit, tc.events)
			if len(got) != want {
				t.Fatalf("got %d events, want %d", len(got), want)
			}
			for i, ev := range got {
				if wantAction := fmt.Sprintf("ev-%d", tc.events-want+i); ev.Action != wantAction {
					t.Fatalf("event %d action = %q, want %q", i, ev.Action, wantAction)
				}
			}
		})
	}
}

func TestTailMemoryIsBoundedByLimit(t *testing.T) {
	path := setup(t, Options{MaxSizeBytes: 1 << 30})

	line, err := json.Marshal(Event{ActorType: ActorTypeAdmin, Action: "bulk", Target: strings.Repeat("z", 200), Result: ResultSuccess})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	w := bufio.NewWriter(file)
	const fileBytes = 32 << 20
	for written := 0; written < fileBytes; written += len(line) + 1 {
		_, _ = w.Write(line)
		_ = w.WriteByte('\n')
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	got, err := Tail(10)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}

	runtime.ReadMemStats(&after)

	if len(got) != 10 {
		t.Fatalf("got %d events, want 10", len(got))
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		t.Fatalf("Tail(10) allocated %d bytes on a %d byte file", allocated, fileBytes)
	}
}

func TestRecordConcurrentWithRotation(t *testing.T) {
	path := setup(t, Options{MaxSizeBytes: 2048})

	const writers, perWriter = 8, 50

	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perWriter {
				Record(Event{ActorType: ActorTypeAdmin, Action: fmt.Sprintf("w%d-%d", w, i)})
			}
		}()
	}
	wg.Wait()

	files, err := filepath.Glob(path + "*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	seen := map[string]bool{}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, ln := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if ln == "" {
				continue
			}
			var ev Event
			if err := json.Unmarshal([]byte(ln), &ev); err != nil {
				t.Fatalf("corrupt line in %s: %q", name, ln)
			}
			seen[ev.Action] = true
		}
	}

	if len(seen) != writers*perWriter {
		t.Fatalf("recorded %d distinct events, want %d", len(seen), writers*perWriter)
	}
}
