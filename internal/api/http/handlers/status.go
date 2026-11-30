package handlers

import (
	"os"
	"runtime"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/service/gc"
	"github.com/sowahq/hangar/internal/version"
	"github.com/sowahq/hangar/pkg/sysinfo"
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

	report.checks = append(report.checks, healthCheck{Name: "gc", OK: true})

	return report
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
		"go_version":      runtime.Version(),
		"version":         version.String(),
	})
}
