package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	gcScenarioInterval = "1m"
	gcCollectWait      = 3 * time.Minute
	gcObjectSize       = 6 << 20

	// gcAgedBy puts every chunk past the one-hour grace a sweep leaves new chunks.
	gcAgedBy = 2 * time.Hour
)

func (h *clusterHarness) chunkFiles() map[string]bool {
	files := map[string]bool{}
	for _, id := range trio {
		chunksDir := filepath.Join(h.nodes[id].dataDir, "chunks")
		_ = filepath.Walk(chunksDir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			if info.IsDir() && strings.HasPrefix(info.Name(), ".") {
				return filepath.SkipDir
			}
			if !info.IsDir() && !strings.HasPrefix(info.Name(), ".") {
				files[path] = true
			}
			return nil
		})
	}
	return files
}

func ageFiles(files map[string]bool) {
	old := time.Now().Add(-gcAgedBy)
	for path := range files {
		if err := os.Chtimes(path, old, old); err != nil {
			fatalf("age %s: %v", path, err)
		}
	}
}

func gcPayload() []byte {
	payload := make([]byte, gcObjectSize)
	if _, err := rand.Read(payload); err != nil {
		fatalf("%v", err)
	}
	return payload
}

// runScenarioGC deletes an object, ages every chunk past the grace, and waits for the cluster
// collection to remove the deleted object's chunks from every node while the live object's chunks
// stay and read back from each node.
func runScenarioGC() {
	h := newHarness("gc")
	defer h.cleanup()
	h.gcInterval = gcScenarioInterval
	h.startTrio()

	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	time.Sleep(500 * time.Millisecond)

	ctx := context.Background()
	client := h.s3Client("a", ak, sk)
	put := func(key string, payload []byte) {
		if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key), Body: bytes.NewReader(payload)}); err != nil {
			fatalf("put %s: %v", key, err)
		}
	}

	kept := gcPayload()
	put("kept", kept)
	keptFiles := h.chunkFiles()

	put("deleted", gcPayload())
	orphans := map[string]bool{}
	for path := range h.chunkFiles() {
		if !keptFiles[path] {
			orphans[path] = true
		}
	}
	if len(orphans) == 0 {
		fatalf("the second upload stored no chunk file")
	}
	if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("testbucket"), Key: aws.String("deleted")}); err != nil {
		fatalf("delete: %v", err)
	}

	ageFiles(h.chunkFiles())
	deadline := time.Now().Add(gcCollectWait)
	for left := len(orphans); left > 0; {
		if time.Now().After(deadline) {
			fatalf("%d of %d chunk files of the deleted object remain after %s", left, len(orphans), gcCollectWait)
		}
		time.Sleep(time.Second)
		left = 0
		for path := range orphans {
			if _, err := os.Stat(path); err == nil {
				left++
			}
		}
	}

	for path := range keptFiles {
		if _, err := os.Stat(path); err != nil {
			fatalf("chunk of the live object swept: %v", err)
		}
	}
	for _, id := range trio {
		if err := readBack(h.s3Client(id, ak, sk), "kept", kept); err != nil {
			fatalf("read the live object on %s: %v", id, err)
		}
	}
	fmt.Printf("GC OK (%d orphan chunk files collected, %d live ones kept)\n", len(orphans), len(keptFiles))
}
