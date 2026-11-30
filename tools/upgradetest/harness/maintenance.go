package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/gc"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	maintenanceArg = "__offline-gc"
	scrubReportTop = "\n{\n"
)

type GCStats = gc.GCStats

type ScrubStats struct {
	TotalChunks  int
	BytesScanned int64
	Corrupted    int
	Quarantined  int
	MissingFiles int
	DanglingRefs int
}

func (s ScrubStats) Clean() error {
	if s.Corrupted != 0 || s.Quarantined != 0 || s.MissingFiles != 0 || s.DanglingRefs != 0 {
		return fmt.Errorf("scrub not clean: corrupted=%d quarantined=%d missing=%d dangling=%d", s.Corrupted, s.Quarantined, s.MissingFiles, s.DanglingRefs)
	}
	return nil
}

func RunOfflineGCIfRequested() {
	if len(os.Args) != 4 || os.Args[1] != maintenanceArg {
		return
	}

	stats, err := offlineGC(os.Args[2], os.Args[3] == "dry-run")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err := json.NewEncoder(os.Stdout).Encode(stats); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func offlineGC(configPath string, dryRun bool) (*gc.GCStats, error) {
	if err := config.LoadServerConfig(configPath); err != nil {
		return nil, fmt.Errorf("load config %s: %w", configPath, err)
	}
	defer func() { _ = database.Close() }()

	if _, err := storage.OpenChunkBackend(); err != nil {
		return nil, fmt.Errorf("open chunk storage: %w", err)
	}

	stats, err := gc.RunGarbageCollection(context.Background(), dryRun)
	if err != nil {
		return nil, fmt.Errorf("garbage collection: %w", err)
	}
	return stats, nil
}

func RunGC(configPath string, dryRun bool) (GCStats, error) {
	self, err := os.Executable()
	if err != nil {
		return GCStats{}, fmt.Errorf("locate own executable: %w", err)
	}

	mode := "sweep"
	if dryRun {
		mode = "dry-run"
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(self, maintenanceArg, configPath, mode)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return GCStats{}, fmt.Errorf("offline gc %s: %w: %s", mode, err, lastLines(stderr.String(), 10))
	}

	var stats GCStats
	if err := json.Unmarshal(stdout.Bytes(), &stats); err != nil {
		return GCStats{}, fmt.Errorf("decode gc stats %q: %w", stdout.String(), err)
	}
	return stats, nil
}

func RunScrub(binary, configPath string) (ScrubStats, error) {
	var out bytes.Buffer
	cmd := exec.Command(binary, "scrub", "run", "-c", configPath, "--dry-run", "-o", "json")
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return ScrubStats{}, fmt.Errorf("scrub run: %w: %s", err, lastLines(out.String(), 10))
	}

	// Log lines are one-line JSON objects on the same stream; the report is the indented one.
	text := "\n" + out.String()
	idx := strings.LastIndex(text, scrubReportTop)
	if idx < 0 {
		return ScrubStats{}, fmt.Errorf("scrub output has no report: %s", lastLines(text, 10))
	}

	var stats ScrubStats
	if err := json.Unmarshal([]byte(text[idx:]), &stats); err != nil {
		return ScrubStats{}, fmt.Errorf("decode scrub report: %w", err)
	}
	return stats, nil
}

func AgeChunkFiles(dataDir string, age time.Duration) (int, error) {
	past := time.Now().Add(-age)
	aged := 0

	err := filepath.WalkDir(filepath.Join(dataDir, "chunks"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if err := os.Chtimes(path, past, past); err != nil {
			return fmt.Errorf("age %s: %w", path, err)
		}
		aged++
		return nil
	})
	if err != nil {
		return aged, fmt.Errorf("age chunk files: %w", err)
	}
	return aged, nil
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
