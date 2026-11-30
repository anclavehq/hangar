package metrics

import (
	"context"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage"
)

const diskSampleInterval = 30 * time.Second

func StartDiskSampler(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	sample := func() {
		s := diskspace.Snapshot()
		ObserveDisk(s.DiskFree, s.DiskTotal, s.NodeUsed, s.NodeMaxBytes)
		sampleDrives()
		sampleMetadataCopies()
	}

	sample()

	ticker := time.NewTicker(diskSampleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample()
		}
	}
}

func sampleDrives() {
	if _, ok := storage.ActiveChunkBackend().(*storage.LocalECChunkStore); !ok {
		return
	}

	statuses := storage.ActiveChunkBackend().Drives()
	samples := make([]DriveSample, len(statuses))
	for i, st := range statuses {
		samples[i] = DriveSample{Index: st.Index, Online: st.State == "online", FreeBytes: st.FreeBytes, TotalBytes: st.TotalBytes}
	}
	ObserveDrives(samples, storage.DegradedChunks())
}

func sampleMetadataCopies() {
	status := database.LocalStore().MirrorStatus()
	if status == nil {
		return
	}

	samples := make([]MetadataCopySample, len(status.Members))
	for i, c := range status.Members {
		samples[i] = MetadataCopySample{Drive: c.Drive, Online: c.State == database.CopyOnline, Lag: c.Lag}
	}
	ObserveMetadataCopies(samples)
}
