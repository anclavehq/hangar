package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
)

func seedInlineOrphans(b *testing.B, n int) {
	b.Helper()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%032x", i)
		if err := CommitObject(ObjectCommit{Bucket: "b", Current: &Metadatas{Key: id, InlineID: id}, Inline: &InlinePayload{ID: id, Data: []byte("x")}}); err != nil {
			b.Fatal(err)
		}
		if _, err := DeleteMetadataFromBucket("b", id); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSweepOrphanInlinePayloadsSynced(b *testing.B) {
	const orphans = 500

	for i := 0; i < b.N; i++ {
		b.StopTimer()
		if err := database.Init(b.TempDir(), true); err != nil {
			b.Fatal(err)
		}
		seedInlineOrphans(b, orphans)
		start := time.Now()
		b.StartTimer()

		for _, now := range []time.Time{start, start.Add(2 * time.Hour)} {
			live, err := MarkLive(context.Background())
			if err != nil {
				b.Fatal(err)
			}
			_, err = SweepOrphanInlinePayloads(context.Background(), live, false, now, time.Hour)
			live.Close()
			if err != nil {
				b.Fatal(err)
			}
		}

		b.StopTimer()
		_ = database.Close()
	}
}
