package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/pkg/sysinfo"
)

var ErrInsufficientStorage = errors.New("insufficient storage")

const usageCacheTTL = 30 * time.Second

var (
	usageMu        sync.Mutex
	usageBytes     int64 = unknownUsage
	usageMeasured  time.Time
	usageMeasuring bool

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

	return Stats{
		DataPath:     dataPath,
		DiskFree:     sysinfo.DiskFreeBytes(dataPath),
		DiskTotal:    sysinfo.DiskTotalBytes(dataPath),
		NodeUsed:     cachedNodeUsage(dataPath),
		MinFreeBytes: config.MinFreeBytes(),
		MinFreePct:   config.MinFreePct(),
		NodeMaxBytes: config.NodeMaxBytes(),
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
	if extra < 0 {
		extra = 0
	}

	dataPath := config.DataPath()

	if err := checkFreeSpace(dataPath, extra); err != nil {
		return err
	}

	nodeMax := config.NodeMaxBytes()
	if nodeMax > 0 {
		used := cachedNodeUsage(dataPath)

		if used >= 0 && used+extra > nodeMax {
			return ErrInsufficientStorage
		}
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

func cachedNodeUsage(dataPath string) int64 {
	usageMu.Lock()
	defer usageMu.Unlock()

	stale := usageMeasured.IsZero() || time.Since(usageMeasured) >= usageCacheTTL
	if stale && !usageMeasuring {
		usageMeasuring = true
		go refreshUsage(dataPath)
	}

	return usageBytes
}

func refreshUsage(dataPath string) {
	measured := measureUsage(dataPath)

	usageMu.Lock()
	usageBytes = measured
	usageMeasured = time.Now()
	usageMeasuring = false
	usageMu.Unlock()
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
	usageBytes = unknownUsage
	usageMu.Unlock()
}
