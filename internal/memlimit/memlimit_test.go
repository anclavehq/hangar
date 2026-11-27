package memlimit

import (
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

func writeLimitFile(t *testing.T, root, name, content string) {
	t.Helper()

	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestCgroupLimit(t *testing.T) {
	tests := []struct {
		name      string
		files     map[string]string
		wantLimit int64
		wantFound bool
		wantErr   bool
	}{
		{name: "no cgroup files", files: nil},
		{name: "v2 limit", files: map[string]string{cgroupV2File: "2147483648\n"}, wantLimit: 2 << 30, wantFound: true},
		{name: "v2 unlimited", files: map[string]string{cgroupV2File: "max\n"}},
		{name: "v2 zero", files: map[string]string{cgroupV2File: "0\n"}},
		{name: "v2 garbage", files: map[string]string{cgroupV2File: "lots\n"}, wantErr: true},
		{name: "v1 limit", files: map[string]string{cgroupV1File: "536870912\n"}, wantLimit: 512 << 20, wantFound: true},
		{name: "v1 unlimited sentinel", files: map[string]string{cgroupV1File: "9223372036854771712\n"}},
		{name: "v2 wins over v1", files: map[string]string{cgroupV2File: "1073741824", cgroupV1File: "536870912"}, wantLimit: 1 << 30, wantFound: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range tc.files {
				writeLimitFile(t, root, name, content)
			}

			limit, found, err := CgroupLimit(root)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if limit != tc.wantLimit || found != tc.wantFound {
				t.Fatalf("got (%d, %v), want (%d, %v)", limit, found, tc.wantLimit, tc.wantFound)
			}
		})
	}
}

func TestApply(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		setEnv     bool
		cgroup     string
		wantSource Source
		wantLimit  int64
	}{
		{name: "cgroup limit sets soft limit", cgroup: "2147483648", wantSource: SourceCgroup, wantLimit: SoftLimit(2 << 30)},
		{name: "unlimited cgroup leaves runtime default", cgroup: "max", wantSource: SourceNone, wantLimit: math.MaxInt64},
		{name: "missing cgroup leaves runtime default", wantSource: SourceNone, wantLimit: math.MaxInt64},
		{name: "env always wins", env: "1GiB", setEnv: true, cgroup: "2147483648", wantSource: SourceEnv, wantLimit: math.MaxInt64},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			previous := debug.SetMemoryLimit(math.MaxInt64)
			t.Cleanup(func() { debug.SetMemoryLimit(previous) })

			if tc.setEnv {
				t.Setenv(goMemLimitEnv, tc.env)
			} else {
				t.Setenv(goMemLimitEnv, "")
				if err := os.Unsetenv(goMemLimitEnv); err != nil {
					t.Fatalf("unset %s: %v", goMemLimitEnv, err)
				}
			}

			root := t.TempDir()
			if tc.cgroup != "" {
				writeLimitFile(t, root, cgroupV2File, tc.cgroup)
			}

			got, err := Apply(root)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if got.Source != tc.wantSource || got.Limit != tc.wantLimit {
				t.Fatalf("got source %d limit %d, want source %d limit %d", got.Source, got.Limit, tc.wantSource, tc.wantLimit)
			}
			if Effective() != tc.wantLimit {
				t.Fatalf("runtime limit %d, want %d", Effective(), tc.wantLimit)
			}
		})
	}
}

func TestSoftLimit(t *testing.T) {
	tests := []struct {
		hard int64
		want int64
	}{
		{hard: 2 << 30, want: 1610612700},
		{hard: 100, want: 75},
		{hard: 0, want: 0},
	}

	for _, tc := range tests {
		if got := SoftLimit(tc.hard); got != tc.want {
			t.Errorf("SoftLimit(%d) = %d, want %d", tc.hard, got, tc.want)
		}
	}
}

func TestApplyGCPercent(t *testing.T) {
	tests := []struct {
		name   string
		env    string
		setEnv bool
		want   int
	}{
		{name: "unset env uses the server default", want: defaultGCPercent},
		{name: "env always wins", env: "200", setEnv: true, want: 100},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			previous := debug.SetGCPercent(100)
			t.Cleanup(func() { debug.SetGCPercent(previous) })

			t.Setenv(goGCEnv, tc.env)
			if !tc.setEnv {
				if err := os.Unsetenv(goGCEnv); err != nil {
					t.Fatalf("unset %s: %v", goGCEnv, err)
				}
			}

			ApplyGCPercent()

			if got := debug.SetGCPercent(previous); got != tc.want {
				t.Fatalf("gc percent %d, want %d", got, tc.want)
			}
		})
	}
}
