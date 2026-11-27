package memlimit

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	CgroupRoot = "/sys/fs/cgroup"

	goMemLimitEnv = "GOMEMLIMIT"
	softLimitPct  = 75

	goGCEnv          = "GOGC"
	defaultGCPercent = 50

	cgroupV2File      = "memory.max"
	cgroupV1File      = "memory/memory.limit_in_bytes"
	cgroupUnlimited   = "max"
	cgroupV1Unlimited = int64(1) << 62
)

type Source int

const (
	SourceNone Source = iota
	SourceEnv
	SourceCgroup
)

type Result struct {
	Source      Source
	Limit       int64
	CgroupLimit int64
}

func Apply(root string) (Result, error) {
	if _, set := os.LookupEnv(goMemLimitEnv); set {
		return Result{Source: SourceEnv, Limit: Effective()}, nil
	}

	cgroupLimit, found, err := CgroupLimit(root)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{Source: SourceNone, Limit: Effective()}, nil
	}

	limit := SoftLimit(cgroupLimit)
	debug.SetMemoryLimit(limit)
	return Result{Source: SourceCgroup, Limit: limit, CgroupLimit: cgroupLimit}, nil
}

func ApplyGCPercent() {
	if _, set := os.LookupEnv(goGCEnv); set {
		return
	}
	debug.SetGCPercent(defaultGCPercent)
}

func SoftLimit(hardLimit int64) int64 {
	return hardLimit / 100 * softLimitPct
}

func Effective() int64 {
	return debug.SetMemoryLimit(-1)
}

func IsLimited(limit int64) bool {
	return limit > 0 && limit < math.MaxInt64
}

func CgroupLimit(root string) (int64, bool, error) {
	for _, name := range []string{cgroupV2File, cgroupV1File} {
		limit, found, err := readLimitFile(filepath.Join(root, name))
		if err != nil || found {
			return limit, found, err
		}
	}
	return 0, false, nil
}

func readLimitFile(path string) (int64, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read memory limit %s: %w", path, err)
	}

	value := strings.TrimSpace(string(raw))
	if value == cgroupUnlimited {
		return 0, false, nil
	}

	limit, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("parse memory limit %s value %q: %w", path, value, err)
	}
	if limit <= 0 || limit >= cgroupV1Unlimited {
		return 0, false, nil
	}
	return limit, true, nil
}
