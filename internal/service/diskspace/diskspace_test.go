package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/pkg/sysinfo"
)

func setDataDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	cfg := config.ServerConfig()
	prev := cfg.DataDirectory
	cfg.DataDirectory = dir

	t.Cleanup(func() {
		cfg.DataDirectory = prev
		config.SetDiskSafeguardForTest(0, 0, 0)
		InvalidateUsageCache()
	})

	return dir
}

func TestCheckMinFreeBytes(t *testing.T) {
	dir := setDataDir(t)
	_ = dir

	cases := []struct {
		name      string
		minFree   int64
		extra     int64
		wantBlock bool
	}{
		{name: "disabled", minFree: 0, extra: 0, wantBlock: false},
		{name: "huge threshold blocks", minFree: 1 << 62, extra: 0, wantBlock: true},
		{name: "huge threshold blocks with extra", minFree: 1 << 60, extra: 1 << 60, wantBlock: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.SetDiskSafeguardForTest(tc.minFree, 0, 0)
			InvalidateUsageCache()

			err := Check(tc.extra)
			gotBlock := errors.Is(err, ErrInsufficientStorage)

			if gotBlock != tc.wantBlock {
				t.Fatalf("Check(%d) min_free=%d: block=%v want=%v err=%v", tc.extra, tc.minFree, gotBlock, tc.wantBlock, err)
			}
		})
	}
}

func TestCheckMinFreePct(t *testing.T) {
	setDataDir(t)

	cases := []struct {
		name      string
		minPct    int
		wantBlock bool
	}{
		{name: "disabled", minPct: 0, wantBlock: false},
		{name: "require 99 pct free blocks on used disk", minPct: 99, wantBlock: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.SetDiskSafeguardForTest(0, tc.minPct, 0)
			InvalidateUsageCache()

			err := Check(0)
			gotBlock := errors.Is(err, ErrInsufficientStorage)

			if gotBlock != tc.wantBlock {
				t.Fatalf("Check min_free_pct=%d: block=%v want=%v err=%v", tc.minPct, gotBlock, tc.wantBlock, err)
			}
		})
	}
}

func TestCheckNodeMaxBytes(t *testing.T) {
	dir := setDataDir(t)

	if err := os.WriteFile(filepath.Join(dir, "blob.dat"), make([]byte, 1024), 0o644); err != nil {
		t.Fatalf("seed dir: %v", err)
	}

	cases := []struct {
		name      string
		nodeMax   int64
		extra     int64
		wantBlock bool
	}{
		{name: "disabled", nodeMax: 0, extra: 0, wantBlock: false},
		{name: "high cap allows", nodeMax: 1 << 30, extra: 0, wantBlock: false},
		{name: "tight cap blocks", nodeMax: 512, extra: 0, wantBlock: true},
		{name: "exact cap with extra blocks", nodeMax: 1024, extra: 1, wantBlock: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.SetDiskSafeguardForTest(0, 0, tc.nodeMax)
			InvalidateUsageCache()
			refreshUsage(dir)

			err := Check(tc.extra)
			gotBlock := errors.Is(err, ErrInsufficientStorage)

			if gotBlock != tc.wantBlock {
				t.Fatalf("Check(extra=%d) node_max=%d: block=%v want=%v err=%v", tc.extra, tc.nodeMax, gotBlock, tc.wantBlock, err)
			}
		})
	}
}

func TestCheckDoesNotWalkOnRequestPath(t *testing.T) {
	setDataDir(t)

	release := make(chan struct{})
	started := make(chan struct{}, 1)
	prevMeasure := measureUsage
	measureUsage = func(string) int64 {
		started <- struct{}{}
		<-release
		return 1 << 40
	}
	t.Cleanup(func() { measureUsage = prevMeasure })

	cases := []struct {
		name    string
		nodeMax int64
	}{
		{name: "first check with no measurement yet", nodeMax: 1024},
		{name: "check while a measurement is running", nodeMax: 1024},
	}

	config.SetDiskSafeguardForTest(0, 0, 1024)
	InvalidateUsageCache()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.SetDiskSafeguardForTest(0, 0, tc.nodeMax)

			done := make(chan error, 1)
			go func() { done <- Check(0) }()

			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Check with unknown usage: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Check blocked on the data directory walk")
			}
		})
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background usage measurement never started")
	}
	close(release)

	waitForMeasurement()

	if err := Check(0); !errors.Is(err, ErrInsufficientStorage) {
		t.Fatalf("Check after background measurement: %v, want ErrInsufficientStorage", err)
	}
}

func waitForMeasurement() {
	for {
		usageMu.Lock()
		measuring := usageMeasuring
		usageMu.Unlock()

		if !measuring {
			return
		}
		runtime.Gosched()
	}
}

func TestSnapshotShape(t *testing.T) {
	setDataDir(t)
	config.SetDiskSafeguardForTest(123, 5, 4096)
	InvalidateUsageCache()

	s := Snapshot()

	if s.MinFreeBytes != 123 || s.MinFreePct != 5 || s.NodeMaxBytes != 4096 {
		t.Fatalf("snapshot config fields wrong: %+v", s)
	}

	if s.DataPath == "" {
		t.Fatalf("snapshot data path empty")
	}
}

func TestMetadataReserve(t *testing.T) {
	cases := []struct {
		name  string
		total int64
		want  int64
	}{
		{name: "unknown size reserves nothing", total: -1, want: 0},
		{name: "empty filesystem reserves nothing", total: 0, want: 0},
		{name: "small disk reserves five percent", total: 8 << 30, want: (8 << 30) / 20},
		{name: "tmpfs sized disk reserves five percent", total: 1 << 30, want: (1 << 30) / 20},
		{name: "large disk is capped", total: 2 << 40, want: 1 << 30},
		{name: "cap boundary", total: 20 << 30, want: 1 << 30},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := metadataReserve(tc.total); got != tc.want {
				t.Fatalf("metadataReserve(%d) = %d, want %d", tc.total, got, tc.want)
			}
		})
	}
}

func TestCheckKeepsMetadataReserveWithoutConfig(t *testing.T) {
	dir := setDataDir(t)
	config.SetDiskSafeguardForTest(0, 0, 0)
	InvalidateUsageCache()

	free := sysinfo.DiskFreeBytes(dir)
	reserve := metadataReserve(sysinfo.DiskTotalBytes(dir))
	if free < 0 || free < 2*reserve {
		t.Skipf("data filesystem too full to exercise the reserve: free=%d reserve=%d", free, reserve)
	}

	cases := []struct {
		name      string
		extra     int64
		wantBlock bool
	}{
		{name: "small write passes", extra: 4 << 10, wantBlock: false},
		{name: "write eating the reserve blocks", extra: free - reserve/2, wantBlock: true},
		{name: "write filling the disk blocks", extra: free, wantBlock: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.extra)
			if gotBlock := errors.Is(err, ErrInsufficientStorage); gotBlock != tc.wantBlock {
				t.Fatalf("Check(%d) with reserve %d: block=%v want=%v err=%v", tc.extra, reserve, gotBlock, tc.wantBlock, err)
			}
		})
	}
}
