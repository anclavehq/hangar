package audit

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestRotationPruneDoesNotBlockRecord(t *testing.T) {
	tests := []struct {
		name string
		opts Options
	}{
		{name: "prune by count", opts: Options{MaxSizeBytes: 200, MaxBackups: 1}},
		{name: "prune by age", opts: Options{MaxSizeBytes: 200, RetentionDays: 1}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := setup(t, tt.opts)

			for i := range 3 {
				backup := path + "." + strings.Repeat("0", i+1)
				if err := os.WriteFile(backup, []byte("old\n"), 0o600); err != nil {
					t.Fatalf("seed backup: %v", err)
				}
				stale := time.Now().AddDate(0, 0, -10)
				if err := os.Chtimes(backup, stale, stale); err != nil {
					t.Fatalf("age backup: %v", err)
				}
			}

			concurrentRecordDone := make(chan struct{})
			blocked := make(chan struct{}, 1)
			var triggered bool
			removeBackup = func(name string) error {
				if !triggered {
					triggered = true
					go func() {
						Record(Event{ActorType: ActorTypeSystem, Action: "during-prune"})
						close(concurrentRecordDone)
					}()
					select {
					case <-concurrentRecordDone:
					case <-time.After(2 * time.Second):
						blocked <- struct{}{}
					}
				}
				return os.Remove(name)
			}
			t.Cleanup(func() { removeBackup = os.Remove })

			Record(Event{ActorType: ActorTypeSystem, Action: "fill", Target: strings.Repeat("x", 150)})
			Record(Event{ActorType: ActorTypeSystem, Action: "rotate", Target: strings.Repeat("y", 150)})

			if !triggered {
				t.Fatalf("rotation did not prune any backup")
			}
			select {
			case <-blocked:
				t.Fatalf("Record blocked while rotation pruning ran")
			default:
			}

			<-concurrentRecordDone
		})
	}
}
