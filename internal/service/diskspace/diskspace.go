package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/pkg/sysinfo"
)

var (
	ErrInsufficientStorage = errors.New("insufficient storage")
	ErrDrivesUnavailable   = errors.New("not enough drives online to store the chunk")
)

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

	layout := drives.Load()
	if layout == nil {
		if err := checkFreeSpace(dataPath, pending); err != nil {
			return err
		}
	} else {
		if err := checkFreeSpace(dataPath, 0); err != nil {
			return err
		}
		if err := layout.check(pending); err != nil {
			return err
		}
		pending = layout.onDisk(pending)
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

type driveLayout struct {
	paths  []string
	data   int
	parity int
}

var (
	drives         atomic.Pointer[driveLayout]
	metadataCopies atomic.Int32
)

// ConfigureMetadataCopies keeps the metadata reserve on the first count drives by format index,
// which hold the metadata copies: a copy that runs out of space leaves the mirror.
func ConfigureMetadataCopies(count int) {
	metadataCopies.Store(int32(count))
}

// ConfigureDrives makes space checks follow the drives that hold the chunks instead of the data
// directory alone: a drive set of data+parity drives in format index order, or one drive with no
// parity. No paths restores the single-directory checks.
func ConfigureDrives(paths []string, data, parity int) {
	if len(paths) == 0 {
		drives.Store(nil)
		return
	}
	drives.Store(&driveLayout{paths: paths, data: data, parity: parity})
}

func (l *driveLayout) onDisk(logical int64) int64 {
	k := int64(l.data)
	return (logical*(k+int64(l.parity)) + k - 1) / k
}

// writeQuorum is how many drives must take a write: data+1 in a drive set, the drive itself alone.
func (l *driveLayout) writeQuorum() int {
	return l.data + min(l.parity, 1)
}

// check refuses a write unless enough drives can take their share of it: each drive receives
// about onDisk/N bytes, and a write needs the write quorum of drives to be acknowledged.
func (l *driveLayout) check(pending int64) error {
	n := int64(len(l.paths))
	share := (l.onDisk(pending) + n - 1) / n

	reachable, roomy := 0, 0
	for _, path := range l.paths {
		reached, room := driveHasRoom(path, share)
		if reached {
			reachable++
		}
		if room {
			roomy++
		}
	}

	switch {
	case reachable < l.writeQuorum():
		return ErrDrivesUnavailable
	case roomy < l.writeQuorum(), !l.metadataHasRoom(share):
		return ErrInsufficientStorage
	default:
		return nil
	}
}

func (l *driveLayout) metadataHasRoom(share int64) bool {
	count := min(int(metadataCopies.Load()), len(l.paths))
	for _, path := range l.paths[:count] {
		free := sysinfo.DiskFreeBytes(path)
		if free < 0 {
			continue
		}
		if free-share < metadataReserve(sysinfo.DiskTotalBytes(path)) {
			return false
		}
	}
	return true
}

func driveHasRoom(path string, extra int64) (reachable, room bool) {
	free := sysinfo.DiskFreeBytes(path)
	if free < 0 {
		supported := diskStatsSupported()
		return !supported, !supported
	}
	return true, freeAbove(path, free, extra)
}

func freeAbove(path string, free, extra int64) bool {

	total := sysinfo.DiskTotalBytes(path)
	projected := free - extra
	if projected < config.MinFreeBytes() {
		return false
	}

	minPct := config.MinFreePct()
	return minPct <= 0 || total <= 0 || projected >= total*int64(minPct)/100
}

var diskStatsSupported = sync.OnceValue(func() bool {
	return sysinfo.DiskFreeBytes(os.TempDir()) >= 0
})

func usageRoots(dataPath string) []string {
	roots := []string{dataPath}
	if layout := drives.Load(); layout != nil {
		roots = append(roots, layout.paths...)
	}
	return roots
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
	var measured int64
	for _, root := range usageRoots(dataPath) {
		size := measureUsage(root)
		if size < 0 {
			measured = -1
			break
		}
		measured += size
	}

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
