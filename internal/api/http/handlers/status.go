package handlers

import (
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/gc"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/driveset"
	"github.com/anclavehq/hangar/internal/version"
	"github.com/anclavehq/hangar/pkg/sysinfo"
)

const (
	statusOK       = "ok"
	statusDegraded = "degraded"
)

type healthCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type healthReport struct {
	status   string
	dbOK     bool
	dataOK   bool
	diskFree int64
	checks   []healthCheck
}

func Status(isAdmin func(*fiber.Ctx) bool) fiber.Handler {
	return func(c *fiber.Ctx) error {
		report := checkHealth()
		if isAdmin(c) {
			return detailedStatus(c, report)
		}

		if report.status != statusOK {
			c.Status(fiber.StatusServiceUnavailable)
		}
		return response.JSON(c, fiber.Map{"status": report.status, "version": version.String()})
	}
}

func checkHealth() healthReport {
	report := healthReport{status: statusOK, dbOK: true, dataOK: true, checks: make([]healthCheck, 0, 4)}

	db := database.LocalStore()
	if db == nil {
		report.dbOK = false
		report.checks = append(report.checks, healthCheck{Name: "db", OK: false, Detail: "not initialized"})
	} else if _, err := db.Exist([]byte("__healthcheck__")); err != nil {
		report.dbOK = false
		report.checks = append(report.checks, healthCheck{Name: "db", OK: false, Detail: "check failed"})
	} else {
		report.checks = append(report.checks, healthCheck{Name: "db", OK: true})
	}
	if !report.dbOK {
		report.status = statusDegraded
	}

	dataPath := config.DataPath()
	if _, err := os.Stat(dataPath); err != nil {
		report.dataOK = false
		report.status = statusDegraded
		report.checks = append(report.checks, healthCheck{Name: "data_dir", OK: false, Detail: "unavailable"})
	} else {
		report.checks = append(report.checks, healthCheck{Name: "data_dir", OK: true})
	}

	report.diskFree = sysinfo.DiskFreeBytes(dataPath)
	if report.diskFree < 0 {
		report.checks = append(report.checks, healthCheck{Name: "disk_free", OK: false, Detail: "unsupported platform"})
	} else {
		report.checks = append(report.checks, healthCheck{Name: "disk_free", OK: true})
	}

	if driveSet, ok := storage.ActiveChunkBackend().(*storage.LocalECChunkStore); ok {
		report.checkDrives(driveSet)
	}
	if mirror := db.MirrorStatus(); mirror != nil {
		report.checkMetadata(mirror)
	}

	report.checks = append(report.checks, healthCheck{Name: "gc", OK: true})

	return report
}

// checkDrives flags any drive that is not online, but only degrades the node once too few drives
// remain to acknowledge a write.
func (r *healthReport) checkDrives(store *storage.LocalECChunkStore) {
	set := store.DriveSet()

	online := 0
	for _, d := range set.Drives() {
		if d.State() == driveset.StateOnline {
			online++
		}
	}

	check := healthCheck{Name: "drives", OK: online == set.Total()}
	if !check.OK {
		check.Detail = fmt.Sprintf("%d of %d drives online", online, set.Total())
	}
	if set.WritableCount() < set.Data+1 {
		r.status = statusDegraded
		check.Detail = fmt.Sprintf("%d of %d drives writable, %d needed to store data", set.WritableCount(), set.Total(), set.Data+1)
	}
	r.checks = append(r.checks, check)
}

// checkMetadata flags a metadata copy out of the mirror; the node is degraded only once no copy
// takes writes.
func (r *healthReport) checkMetadata(mirror *database.MirrorStatus) {
	check := healthCheck{Name: "metadata", OK: mirror.Live == mirror.Copies}
	if !check.OK {
		check.Detail = fmt.Sprintf("%d of %d metadata copies online", mirror.Live, mirror.Copies)
	}
	if mirror.Live == 0 {
		r.status = statusDegraded
	}
	r.checks = append(r.checks, check)
}

func detailedStatus(c *fiber.Ctx, report healthReport) error {
	lastTick := gc.LastTick()
	gcStr := ""
	if !lastTick.IsZero() {
		gcStr = lastTick.UTC().Format(time.RFC3339)
	}

	return response.JSON(c, fiber.Map{
		"status":          report.status,
		"db":              report.dbOK,
		"data_dir_ok":     report.dataOK,
		"disk_free_bytes": report.diskFree,
		"gc_last_tick":    gcStr,
		"checks":          report.checks,
		"drives":          storage.ActiveChunkBackend().Drives(),
		"degraded_chunks": storage.DegradedChunks(),
		"go_version":      runtime.Version(),
		"version":         version.String(),
	})
}
