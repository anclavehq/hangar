package database

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) advance(d time.Duration) {
	c.now = c.now.Add(d)
}

type stallStep struct {
	begin   string
	end     bool
	advance time.Duration
}

func newTestStallMonitor(clock *fakeClock, out *bytes.Buffer) *writeStallMonitor {
	logger := &log.Logger{Level: log.InfoLevel, Writer: &log.IOWriter{Writer: out}}
	return &writeStallMonitor{logger: logger, now: func() time.Time { return clock.now }}
}

func decodeLogLines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()

	var entries []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

func TestWriteStallMonitorStats(t *testing.T) {
	tests := []struct {
		name  string
		steps []stallStep
		want  WriteStallStats
	}{
		{name: "no stall", want: WriteStallStats{}},
		{
			name:  "single stall",
			steps: []stallStep{{begin: "memtable count limit reached"}, {advance: 3 * time.Second}, {end: true}},
			want:  WriteStallStats{Count: 1, Total: 3 * time.Second, Longest: 3 * time.Second},
		},
		{
			name: "stalls accumulate and keep the longest",
			steps: []stallStep{
				{begin: "memtable count limit reached"}, {advance: time.Second}, {end: true},
				{advance: time.Minute},
				{begin: "L0 file count limit exceeded"}, {advance: 4 * time.Second}, {end: true},
			},
			want: WriteStallStats{Count: 2, Total: 5 * time.Second, Longest: 4 * time.Second},
		},
		{
			name:  "end without begin is ignored",
			steps: []stallStep{{end: true}},
			want:  WriteStallStats{},
		},
		{
			name:  "ongoing stall is not counted",
			steps: []stallStep{{begin: "memtable count limit reached"}, {advance: time.Hour}},
			want:  WriteStallStats{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
			m := newTestStallMonitor(clock, &bytes.Buffer{})

			for _, step := range tc.steps {
				switch {
				case step.begin != "":
					m.begin(pebble.WriteStallBeginInfo{Reason: step.begin})
				case step.end:
					m.end()
				default:
					clock.advance(step.advance)
				}
			}

			if got := m.snapshot(); got != tc.want {
				t.Fatalf("stats = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWriteStallMonitorLogs(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	out := &bytes.Buffer{}
	m := newTestStallMonitor(clock, out)
	listener := m.eventListener()

	listener.WriteStallBegin(pebble.WriteStallBeginInfo{Reason: "memtable count limit reached"})
	clock.advance(1500 * time.Millisecond)
	listener.WriteStallEnd()
	listener.BackgroundError(errors.New("disk full"))

	entries := decodeLogLines(t, out)
	if len(entries) != 3 {
		t.Fatalf("got %d log lines, want 3: %s", len(entries), out.String())
	}

	tests := []struct {
		name  string
		entry map[string]any
		level string
		field string
		value any
	}{
		{name: "begin carries the reason", entry: entries[0], level: "warn", field: "reason", value: "memtable count limit reached"},
		{name: "end carries the duration", entry: entries[1], level: "warn", field: "duration", value: float64(1500)},
		{name: "end carries the reason", entry: entries[1], level: "warn", field: "reason", value: "memtable count limit reached"},
		{name: "background error is logged", entry: entries[2], level: "error", field: "error", value: "disk full"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.entry["level"] != tc.level {
				t.Fatalf("level = %v, want %s", tc.entry["level"], tc.level)
			}
			if tc.entry[tc.field] != tc.value {
				t.Fatalf("%s = %v (%T), want %v", tc.field, tc.entry[tc.field], tc.entry[tc.field], tc.value)
			}
		})
	}
}

func TestWriteStallMonitorThrottlesBackgroundErrors(t *testing.T) {
	type errorStep struct {
		advance time.Duration
		err     string
	}

	tests := []struct {
		name           string
		steps          []errorStep
		wantLogged     []string
		wantSuppressed []float64
	}{
		{
			name:           "first error is logged",
			steps:          []errorStep{{err: "no space left on device"}},
			wantLogged:     []string{"no space left on device"},
			wantSuppressed: []float64{0},
		},
		{
			name: "retry storm inside the interval is collapsed",
			steps: []errorStep{
				{err: "no space left on device"},
				{advance: time.Millisecond, err: "no space left on device"},
				{advance: time.Millisecond, err: "no space left on device"},
			},
			wantLogged:     []string{"no space left on device"},
			wantSuppressed: []float64{0},
		},
		{
			name: "next error after the interval reports the suppressed count",
			steps: []errorStep{
				{err: "no space left on device"},
				{advance: time.Second, err: "no space left on device"},
				{advance: time.Second, err: "no space left on device"},
				{advance: backgroundErrorLogInterval, err: "input/output error"},
			},
			wantLogged:     []string{"no space left on device", "input/output error"},
			wantSuppressed: []float64{0, 2},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
			out := &bytes.Buffer{}
			m := newTestStallMonitor(clock, out)

			for _, step := range tc.steps {
				clock.advance(step.advance)
				m.backgroundError(errors.New(step.err))
			}

			entries := decodeLogLines(t, out)
			if len(entries) != len(tc.wantLogged) {
				t.Fatalf("got %d log lines, want %d: %s", len(entries), len(tc.wantLogged), out.String())
			}
			for i, entry := range entries {
				if entry["error"] != tc.wantLogged[i] || entry["suppressed"] != tc.wantSuppressed[i] {
					t.Fatalf("line %d = %v, want error %q suppressed %v", i, entry, tc.wantLogged[i], tc.wantSuppressed[i])
				}
			}
		})
	}
}
