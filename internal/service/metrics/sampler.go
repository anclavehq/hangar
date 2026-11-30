package metrics

import (
	"context"
	"time"

	"github.com/sowahq/hangar/internal/service/diskspace"
	"github.com/sowahq/hangar/internal/storage"
)

const diskSampleInterval = 30 * time.Second

func StartDiskSampler(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	sample := func() {
		s := diskspace.Snapshot()
		ObserveDisk(s.DiskFree, s.DiskTotal, s.NodeUsed, s.NodeMaxBytes)
		sampleDrives()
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
