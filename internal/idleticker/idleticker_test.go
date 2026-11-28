package idleticker

import (
	"testing"
	"time"
)

const testPeriod = 20 * time.Millisecond

func TestTickerChannel(t *testing.T) {
	tests := []struct {
		name     string
		calls    []bool
		wantTick bool
	}{
		{name: "idle from the start", calls: []bool{false}, wantTick: false},
		{name: "work pending", calls: []bool{true}, wantTick: true},
		{name: "work drained", calls: []bool{true, false}, wantTick: false},
		{name: "work resumes after idle", calls: []bool{true, false, true}, wantTick: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ticker := New(testPeriod)
			t.Cleanup(ticker.Stop)

			var ch <-chan time.Time
			for _, hasWork := range tt.calls {
				ch = ticker.C(hasWork)
			}

			if !tt.wantTick {
				if ch != nil {
					t.Fatal("idle ticker returned a live channel")
				}
				return
			}

			select {
			case <-ch:
			case <-time.After(50 * testPeriod):
				t.Fatal("no tick while work is pending")
			}
		})
	}
}

func TestTickerRearmsFullPeriodAfterIdle(t *testing.T) {
	ticker := New(testPeriod)
	t.Cleanup(ticker.Stop)

	<-ticker.C(true)
	ticker.C(false)
	time.Sleep(3 * testPeriod)

	armedAt := time.Now()
	<-ticker.C(true)

	if waited := time.Since(armedAt); waited < testPeriod/2 {
		t.Fatalf("stale tick delivered %v after re-arming, want about %v", waited, testPeriod)
	}
}

func TestNotifyNeverBlocks(t *testing.T) {
	tests := []struct {
		name    string
		notifys int
	}{
		{name: "single notify", notifys: 1},
		{name: "coalesced notifies", notifys: 5},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ticker := New(testPeriod)
			t.Cleanup(ticker.Stop)

			for i := 0; i < tt.notifys; i++ {
				ticker.Notify()
			}

			select {
			case <-ticker.Woken():
			default:
				t.Fatal("Notify did not wake the loop")
			}

			select {
			case <-ticker.Woken():
				t.Fatal("notifies were not coalesced")
			default:
			}
		})
	}
}
