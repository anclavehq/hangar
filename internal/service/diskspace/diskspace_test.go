package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/pkg/sysinfo"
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

func stubUsage(t *testing.T, measured int64) *atomic.Int64 {
	t.Helper()

	walks := &atomic.Int64{}
	prev := measureUsage
	measureUsage = func(string) int64 {
		walks.Add(1)
		return measured
	}
	t.Cleanup(func() { measureUsage = prev })
	return walks
}

func TestNodeUsageMeasuredOnlyWhenCapped(t *testing.T) {
	cases := []struct {
		name      string
		nodeMax   int64
		wantWalks int64
	}{
		{name: "no node cap never walks", nodeMax: 0, wantWalks: 0},
		{name: "node cap reconciles once", nodeMax: 1 << 40, wantWalks: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setDataDir(t)
			walks := stubUsage(t, 4096)
			config.SetDiskSafeguardForTest(0, 0, tc.nodeMax)
			InvalidateUsageCache()

			for i := 0; i < 5; i++ {
				_ = Snapshot()
				_ = Check(0)
				waitForMeasurement()
			}

			if got := walks.Load(); got != tc.wantWalks {
				t.Fatalf("data directory walks=%d want %d", got, tc.wantWalks)
			}
		})
	}
}

func TestUsageCounterIsAuthoritativeAfterReconcile(t *testing.T) {
	cases := []struct {
		name      string
		delta     int64
		wantBlock bool
	}{
		{name: "chunk writes push usage over the cap", delta: 600, wantBlock: true},
		{name: "deletes free room under the cap", delta: -600, wantBlock: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setDataDir(t)
			walks := stubUsage(t, 900)
			config.SetDiskSafeguardForTest(0, 0, 1000)
			InvalidateUsageCache()
			refreshUsage(dir)

			AddUsage(tc.delta)

			err := Check(50)
			if gotBlock := errors.Is(err, ErrInsufficientStorage); gotBlock != tc.wantBlock {
				t.Fatalf("Check after AddUsage(%d): block=%v want=%v err=%v", tc.delta, gotBlock, tc.wantBlock, err)
			}
			if got := walks.Load(); got != 1 {
				t.Fatalf("walks=%d want only the initial reconcile", got)
			}
		})
	}
}

func TestReservationsShareTheRemainingRoom(t *testing.T) {
	cases := []struct {
		name       string
		first      int64
		second     int64
		wantSecond bool
	}{
		{name: "second upload sees the first one's reservation", first: 600, second: 600, wantSecond: false},
		{name: "room left for a smaller upload", first: 600, second: 300, wantSecond: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setDataDir(t)
			stubUsage(t, 0)
			config.SetDiskSafeguardForTest(0, 0, 1000)
			InvalidateUsageCache()
			refreshUsage(dir)

			first, err := Reserve(tc.first)
			if err != nil {
				t.Fatalf("first Reserve: %v", err)
			}
			defer first.Release()

			second, err := Reserve(tc.second)
			if got := err == nil; got != tc.wantSecond {
				t.Fatalf("second Reserve ok=%v want %v err=%v", got, tc.wantSecond, err)
			}
			if second != nil {
				second.Release()
			}
		})
	}
}

func TestReservationRechecksWhileStreaming(t *testing.T) {
	cases := []struct {
		name       string
		reserved   int64
		chunk      int64
		chunks     int
		wantFailAt int
	}{
		{name: "unknown length body fails once the cap is crossed", reserved: 0, chunk: 100, chunks: 20, wantFailAt: 10},
		{name: "declared length within the cap streams fully", reserved: 800, chunk: 100, chunks: 8, wantFailAt: -1},
		{name: "body longer than declared fails past the cap", reserved: 300, chunk: 100, chunks: 20, wantFailAt: 10},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setDataDir(t)
			stubUsage(t, 0)
			config.SetDiskSafeguardForTest(0, 0, 1000)
			InvalidateUsageCache()
			refreshUsage(dir)

			r, err := Reserve(tc.reserved)
			if err != nil {
				t.Fatalf("Reserve: %v", err)
			}
			defer r.Release()

			failedAt := -1
			for i := 0; i < tc.chunks; i++ {
				if err := r.Consume(tc.chunk); err != nil {
					if !errors.Is(err, ErrInsufficientStorage) {
						t.Fatalf("Consume: %v", err)
					}
					failedAt = i
					break
				}
				AddUsage(tc.chunk)
			}

			if failedAt != tc.wantFailAt {
				t.Fatalf("failed at chunk %d want %d", failedAt, tc.wantFailAt)
			}
		})
	}
}

func TestConcurrentReservationsBalance(t *testing.T) {
	setDataDir(t)
	config.SetDiskSafeguardForTest(0, 0, 0)

	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				r, err := Reserve(int64(w * 10))
				if err != nil {
					t.Errorf("Reserve: %v", err)
					return
				}
				_ = r.Consume(int64(i % 7))
				r.Release()
			}
		}(w)
	}
	wg.Wait()

	if got := inflight.Load(); got != 0 {
		t.Fatalf("inflight=%d after every reservation was released", got)
	}
}

func TestCheckFollowsTheDriveSet(t *testing.T) {
	dir := setDataDir(t)

	drives := make([]string, 4)
	for i := range drives {
		drives[i] = filepath.Join(dir, "drive", string(rune('a'+i)))
		if err := os.MkdirAll(drives[i], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	free := sysinfo.DiskFreeBytes(drives[0])
	if free < 0 {
		t.Skip("disk statistics unavailable on this platform")
	}

	cases := []struct {
		name    string
		parity  int
		missing int
		minFree int64
		extra   int64
		want    error
	}{
		{name: "every drive has room", parity: 1},
		{name: "one drive gone with parity 2", parity: 2, missing: 1},
		{name: "one drive gone with parity 1", parity: 1, missing: 1, want: ErrDrivesUnavailable},
		{name: "two drives gone with parity 2", parity: 2, missing: 2, want: ErrDrivesUnavailable},
		{name: "drives too full", parity: 1, minFree: free + 1<<30, want: ErrInsufficientStorage},
		{name: "write larger than a drive share", parity: 1, extra: 8 * free, want: ErrInsufficientStorage},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths := append([]string(nil), drives...)
			for i := 0; i < tc.missing; i++ {
				paths[i] = filepath.Join(dir, "gone", string(rune('a'+i)))
			}

			ConfigureDrives(paths, len(paths)-tc.parity, tc.parity)
			t.Cleanup(func() { ConfigureDrives(nil, 0, 0) })
			config.SetDiskSafeguardForTest(tc.minFree, 0, 0)

			if err := Check(tc.extra); !errors.Is(err, tc.want) {
				t.Fatalf("Check err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCheckKeepsMetadataReserveOnMetadataDrives(t *testing.T) {
	dir := setDataDir(t)
	config.SetDiskSafeguardForTest(0, 0, 0)

	drives := make([]string, 4)
	for i := range drives {
		drives[i] = filepath.Join(dir, "drive", string(rune('a'+i)))
		if err := os.MkdirAll(drives[i], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	free := sysinfo.DiskFreeBytes(drives[0])
	reserve := metadataReserve(sysinfo.DiskTotalBytes(drives[0]))
	if free < 0 || free < 2*reserve {
		t.Skipf("drive filesystem too full to exercise the reserve: free=%d reserve=%d", free, reserve)
	}
	ConfigureDrives(drives, 3, 1)
	t.Cleanup(func() { ConfigureDrives(nil, 0, 0); ConfigureMetadataCopies(0) })

	share := free - reserve/2
	extra := share * 3
	cases := []struct {
		name   string
		copies int
		want   error
	}{
		{name: "no metadata copies", copies: 0},
		{name: "a share eating the reserve of a metadata drive", copies: 2, want: ErrInsufficientStorage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ConfigureMetadataCopies(tc.copies)
			if err := Check(extra); !errors.Is(err, tc.want) {
				t.Fatalf("Check err = %v, want %v", err, tc.want)
			}
		})
	}
}
