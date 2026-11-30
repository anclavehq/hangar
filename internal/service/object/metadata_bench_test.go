package object

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/anclavehq/hangar/internal/storage"
)

const benchListObjects = 1000

func putBenchObjects(b *testing.B, count, size int) {
	b.Helper()

	template := randomBenchTemplate(b, size)
	for i := 0; i < count; i++ {
		body := uniqueBenchBody(template, uint64(i))

		_, err := PutObject(&PutObjectRequest{
			Bucket:        "bench",
			Key:           fmt.Sprintf("obj-%05d", i),
			Body:          bytes.NewReader(body),
			ContentLength: int64(len(body)),
			ContentType:   "application/octet-stream",
			Headers:       storage.ObjectHeaders{UserMetadata: map[string]string{"owner": "bench", "team": "storage"}},
		})
		if err != nil {
			b.Fatalf("PutObject: %v", err)
		}
	}
}

func BenchmarkGetObjectSmall(b *testing.B) {
	setupBenchServer(b)
	putBenchObjects(b, 64, 4<<10)

	b.SetBytes(4 << 10)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		resp, err := GetObject(&GetObjectRequest{Bucket: "bench", Key: fmt.Sprintf("obj-%05d", i%64)})
		if err != nil {
			b.Fatalf("GetObject: %v", err)
		}

		if _, err := io.Copy(io.Discard, resp.Reader); err != nil {
			b.Fatalf("read body: %v", err)
		}

		if closer, ok := resp.Reader.(io.Closer); ok {
			_ = closer.Close()
		}
	}
}

func BenchmarkListObjectsV2Page(b *testing.B) {
	setupBenchServer(b)
	putBenchObjects(b, benchListObjects, 1<<10)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		res, err := ListObjectsV2(&ListObjectsV2Request{Bucket: "bench", MaxKeys: benchListObjects})
		if err != nil {
			b.Fatalf("ListObjectsV2: %v", err)
		}
		if res.KeyCount != benchListObjects {
			b.Fatalf("KeyCount: got=%d want=%d", res.KeyCount, benchListObjects)
		}
	}
}
