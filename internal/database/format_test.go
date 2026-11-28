package database

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/cockroachdb/pebble"
)

const (
	legacyFlushCount   = 20
	legacyKeysPerFlush = 500
	ratchetHelperEnv   = "HANGAR_RATCHET_HELPER_DIR"
)

func legacyKey(flush, i int) []byte {
	return []byte(fmt.Sprintf("legacy/%02d/%05d", flush, i))
}

func writeLegacyStore(t *testing.T, dir string, format pebble.FormatMajorVersion) {
	t.Helper()

	db, err := pebble.Open(dir, &pebble.Options{FormatMajorVersion: format, Logger: nopLogger{}})
	if err != nil {
		t.Fatalf("open legacy store at %v: %v", format, err)
	}

	for flush := 0; flush < legacyFlushCount; flush++ {
		for i := 0; i < legacyKeysPerFlush; i++ {
			if err := db.Set(legacyKey(flush, i), legacyKey(flush, i), pebble.NoSync); err != nil {
				t.Fatalf("seed legacy store: %v", err)
			}
		}
		if err := db.Flush(); err != nil {
			t.Fatalf("flush legacy store: %v", err)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close legacy store: %v", err)
	}
}

func storedFormat(t *testing.T, dir string) pebble.FormatMajorVersion {
	t.Helper()

	db, err := pebble.Open(dir, &pebble.Options{ReadOnly: true, Logger: nopLogger{}})
	if err != nil {
		t.Fatalf("open store read-only: %v", err)
	}
	defer db.Close()

	return db.FormatMajorVersion()
}

func assertLegacyKeys(t *testing.T, db *PebbleDB) {
	t.Helper()

	for flush := 0; flush < legacyFlushCount; flush++ {
		for i := 0; i < legacyKeysPerFlush; i += 97 {
			key := legacyKey(flush, i)
			got, err := db.Get(key)
			if err != nil {
				t.Fatalf("get %s: %v", key, err)
			}
			if string(got) != string(key) {
				t.Fatalf("get %s = %q, want %q", key, got, key)
			}
		}
	}
}

func openAndClose(t *testing.T, dir string) {
	t.Helper()

	db, err := NewPebbleDBWithSync(dir, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	assertLegacyKeys(t, db)

	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

func TestOpenRatchetsStoreFormat(t *testing.T) {
	tests := []struct {
		name   string
		legacy pebble.FormatMajorVersion
		want   pebble.FormatMajorVersion
	}{
		{name: "most compatible store", legacy: pebble.FormatMostCompatible, want: storeFormat},
		{name: "range keys store", legacy: pebble.FormatRangeKeys, want: storeFormat},
		{name: "flushable ingest store", legacy: pebble.FormatFlushableIngest, want: storeFormat},
		{name: "store already at target", legacy: storeFormat, want: storeFormat},
		{name: "newer store is never downgraded", legacy: pebble.FormatNewest, want: pebble.FormatNewest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeLegacyStore(t, dir, tt.legacy)

			for open := 1; open <= 2; open++ {
				openAndClose(t, dir)

				if got := storedFormat(t, dir); got != tt.want {
					t.Fatalf("format after open #%d = %v, want %v", open, got, tt.want)
				}
			}
		})
	}
}

func TestOpenRatchetSurvivesKill(t *testing.T) {
	template := t.TempDir()
	writeLegacyStore(t, template, pebble.FormatMostCompatible)

	tests := []struct {
		name      string
		killAfter time.Duration
	}{
		{name: "kill immediately", killAfter: 0},
		{name: "kill after 2ms", killAfter: 2 * time.Millisecond},
		{name: "kill after 10ms", killAfter: 10 * time.Millisecond},
		{name: "kill after 30ms", killAfter: 30 * time.Millisecond},
		{name: "kill after open completes", killAfter: 2 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "store")
			if err := os.CopyFS(dir, os.DirFS(template)); err != nil {
				t.Fatalf("copy legacy store: %v", err)
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestRatchetHelperProcess$")
			cmd.Env = append(os.Environ(), ratchetHelperEnv+"="+dir)
			if err := cmd.Start(); err != nil {
				t.Fatalf("start helper: %v", err)
			}

			time.Sleep(tt.killAfter)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()

			openAndClose(t, dir)

			if got := storedFormat(t, dir); got != storeFormat {
				t.Fatalf("format after kill and reopen = %v, want %v", got, storeFormat)
			}
		})
	}
}

func TestRatchetHelperProcess(t *testing.T) {
	dir := os.Getenv(ratchetHelperEnv)
	if dir == "" {
		t.Skip("helper process only")
	}

	if _, err := NewPebbleDBWithSync(dir, true); err != nil {
		t.Fatalf("open store: %v", err)
	}

	time.Sleep(time.Hour)
}
