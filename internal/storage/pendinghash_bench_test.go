package storage

import (
	"fmt"
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

func BenchmarkListPendingObjectHashesNothingPending(b *testing.B) {
	testutil.SetupDB(b)

	m := benchMetadata()
	m.ObjectHash = liveTestHash("hashed")
	for i := 0; i < 20000; i++ {
		m.Key = fmt.Sprintf("obj-%06d", i)
		if err := StoreMetadataInBucket("bench", m); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		pending, err := ListPendingObjectHashes(nil, 256)
		if err != nil || len(pending) != 0 {
			b.Fatalf("pending=%d err=%v", len(pending), err)
		}
	}
}
