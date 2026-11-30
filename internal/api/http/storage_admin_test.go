package http

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/service/diskspace"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/internal/testutil"
)

func newDriveSetServer(t *testing.T, n, parity int) (*testServer, *storage.LocalECChunkStore, []string) {
	t.Helper()

	_, drives := testutil.SetupDriveSetServer(t, n, parity, 1<<20)
	store, err := storage.OpenChunkBackend()
	if err != nil {
		t.Fatalf("OpenChunkBackend: %v", err)
	}
	storage.InstallHealer(storage.NewHealer(store, storage.HealerConfig{}))
	t.Cleanup(func() {
		storage.InstallHealer(nil)
		storage.SetChunkStore(nil)
		storage.SetChunkBackend(nil)
		diskspace.ConfigureDrives(nil, 0, 0)
	})
	return serveTestRouter(t), store, drives
}

func decodeAs[T any](t *testing.T, resp *http.Response) T {
	t.Helper()

	var out T
	if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func TestStorageStatusDescribesTheDriveSet(t *testing.T) {
	s, store, drives := newDriveSetServer(t, 4, 1)

	resp := s.do(t, http.MethodGet, "/admin/storage", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	report := decodeAs[storage.StorageReport](t, resp)

	if report.Layout != storage.LayoutDriveSet || report.SetID != store.DriveSet().ID || report.DataShards != 3 || report.ParityShards != 1 || report.WriteQuorum != 4 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Drives) != 4 || report.Heal == nil {
		t.Fatalf("report lists %d drives and heal %v", len(report.Drives), report.Heal)
	}
	for i, d := range report.Drives {
		if d.Path != drives[i] || d.State != "online" || d.ID == "" {
			t.Fatalf("drive %d = %+v", i, d)
		}
	}
}

func TestStorageStatusOfASingleDirectory(t *testing.T) {
	s := newTestServer(t)

	resp := s.do(t, http.MethodGet, "/admin/storage", nil, "")
	report := decodeAs[storage.StorageReport](t, resp)
	if report.Layout != storage.LayoutSingleDirectory || len(report.Drives) != 1 || report.Heal != nil {
		t.Fatalf("report = %+v", report)
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		resp := s.do(t, method, "/admin/storage/heal", nil, "")
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("%s heal status = %d, want 409", method, resp.StatusCode)
		}
		if body := decodeAs[response.ErrorResponse](t, resp); body.Code != response.CodeNoDriveSet {
			t.Fatalf("%s heal code = %s, want %s", method, body.Code, response.CodeNoDriveSet)
		}
	}
}

func TestStorageHealStartsAFullPass(t *testing.T) {
	s, _, _ := newDriveSetServer(t, 4, 1)

	resp := s.do(t, http.MethodPost, "/admin/storage/heal", nil, "")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start status = %d, want 202", resp.StatusCode)
	}
	if st := decodeAs[storage.HealStatus](t, resp); !st.FullPassRequested {
		t.Fatalf("heal status = %+v, want a requested full pass", st)
	}

	resp = s.do(t, http.MethodGet, "/admin/storage/heal", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestStatusReportsAnOfflineDrive(t *testing.T) {
	tests := []struct {
		name       string
		parity     int
		wantStatus string
	}{
		{name: "writes still reach a quorum", parity: 2, wantStatus: "ok"},
		{name: "too few drives for a write", parity: 1, wantStatus: "degraded"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, store, drives := newDriveSetServer(t, 5, tc.parity)

			if err := os.RemoveAll(drives[0]); err != nil {
				t.Fatal(err)
			}
			store.DriveSet().Probe()

			report := decodeAs[struct {
				Status string `json:"status"`
				Checks []struct {
					Name string `json:"name"`
					OK   bool   `json:"ok"`
				} `json:"checks"`
				Drives []storage.DriveStatus `json:"drives"`
			}](t, s.do(t, http.MethodGet, "/status", nil, ""))

			if report.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", report.Status, tc.wantStatus)
			}
			if report.Drives[0].State != "offline" {
				t.Fatalf("drive 0 state = %q, want offline", report.Drives[0].State)
			}
			for _, check := range report.Checks {
				if check.Name == "drives" && check.OK {
					t.Fatal("drives check passes with a drive offline")
				}
			}
		})
	}
}
