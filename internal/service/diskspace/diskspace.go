package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/pkg/sysinfo"
)

var ErrInsufficientStorage = errors.New("insufficient storage")

const (
	reconcileInterval  = time.Hour
	recheckEveryChunks = 16
)

var (
	usageMu        sync.Mutex
	usageMeasured  time.Time
	usageMeasuring bool

	usageBytes atomic.Int64
	usageKnown atomic.Bool
	inflight   atomic.Int64

	measureUsage = measureDir
)

const unknownUsage = -1

type Stats struct {
	DataPath     string
	DiskFree     int64
	DiskTotal    int64
	NodeUsed     int64
	MinFreeBytes int64
	MinFreePct   int
	NodeMaxBytes int64
}

func Snapshot() Stats {
	dataPath := config.DataPath()
	nodeMax := config.NodeMaxBytes()

	return Stats{
		DataPath:     dataPath,
		DiskFree:     sysinfo.DiskFreeBytes(dataPath),
		DiskTotal:    sysinfo.DiskTotalBytes(dataPath),
		NodeUsed:     nodeUsage(dataPath, nodeMax),
		MinFreeBytes: config.MinFreeBytes(),
		MinFreePct:   config.MinFreePct(),
		NodeMaxBytes: nodeMax,
	}
}

const (
	reserveCapBytes = 1 << 30
	reserveDivisor  = 20
)

func metadataReserve(total int64) int64 {
	if total <= 0 {
		return 0
	}
	return min(int64(reserveCapBytes), total/reserveDivisor)
}

func Check(extra int64) error {
	return check(max(extra, 0))
}

func check(extra int64) error {
	dataPath := config.DataPath()
	pending := extra + inflight.Load()

	if err := checkFreeSpace(dataPath, pending); err != nil {
		return err
	}

	nodeMax := config.NodeMaxBytes()
	if nodeMax <= 0 {
		return nil
	}

	used := nodeUsage(dataPath, nodeMax)
	if used >= 0 && used+pending > nodeMax {
		return ErrInsufficientStorage
	}
	return nil
}

func checkFreeSpace(dataPath string, extra int64) error {
	free := sysinfo.DiskFreeBytes(dataPath)
	if free < 0 {
		return nil
	}

	total := sysinfo.DiskTotalBytes(dataPath)
	projected := free - extra

	minFree := max(config.MinFreeBytes(), metadataReserve(total))
	if projected < minFree {
		return ErrInsufficientStorage
	}

	minPct := config.MinFreePct()
	if minPct > 0 && total > 0 && projected < total*int64(minPct)/100 {
		return ErrInsufficientStorage
	}

	return nil
}

type Reservation struct {
	remaining int64
	chunks    int
}

func Reserve(expected int64) (*Reservation, error) {
	expected = max(expected, 0)
	if err := check(expected); err != nil {
		return nil, err
	}

	inflight.Add(expected)
	return &Reservation{remaining: expected}, nil
}

func (r *Reservation) Consume(n int64) error {
	r.chunks++

	covered := min(n, r.remaining)
	r.remaining -= covered
	inflight.Add(-covered)

	extra := n - covered
	if extra == 0 && r.chunks%recheckEveryChunks != 0 {
		return nil
	}
	return check(extra)
}

func (r *Reservation) Release() {
	inflight.Add(-r.remaining)
	r.remaining = 0
}

func AddUsage(delta int64) {
	if usageKnown.Load() {
		usageBytes.Add(delta)
	}
}

func nodeUsage(dataPath string, nodeMax int64) int64 {
	if nodeMax > 0 {
		scheduleReconcile(dataPath)
	}

	if !usageKnown.Load() {
		return unknownUsage
	}
	return usageBytes.Load()
}

func scheduleReconcile(dataPath string) {
	usageMu.Lock()
	defer usageMu.Unlock()

	due := usageMeasured.IsZero() || time.Since(usageMeasured) >= reconcileInterval
	if due && !usageMeasuring {
		usageMeasuring = true
		go refreshUsage(dataPath)
	}
}

func refreshUsage(dataPath string) {
	measured := measureUsage(dataPath)

	usageMu.Lock()
	defer usageMu.Unlock()

	usageMeasured = time.Now()
	usageMeasuring = false

	if measured < 0 {
		return
	}
	usageBytes.Store(measured)
	usageKnown.Store(true)
}

func measureDir(root string) int64 {
	var total int64

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}

		if d.IsDir() {
			return nil
		}

		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}

		total += info.Size()
		return nil
	})

	if err != nil {
		return -1
	}

	return total
}

func InvalidateUsageCache() {
	usageMu.Lock()
	usageMeasured = time.Time{}
	usageKnown.Store(false)
	usageBytes.Store(0)
	usageMu.Unlock()
}
