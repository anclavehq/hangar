package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const clusterBackupObjects = 12

// runScenarioClusterBackup backs up a running 2+1 cluster with one command, changes it, then
// wipes every node and restores each from its part of the backup. The restored nodes vouch for
// each other, so the cluster comes back with no live peer, holding exactly the state of the backup.
func runScenarioClusterBackup() {
	h := newHarness("cluster-backup")
	defer h.cleanup()
	seed := []string{fmt.Sprintf("127.0.0.1:%d", h.port(20))}
	ec := ecOpts{dataShards: 2, parityShards: 1}
	for i, id := range trio {
		var seeds []string
		if i > 0 {
			seeds = seed
		}
		h.addNodeEC(id, h.port(i), h.port(10+i), h.port(20+i), seeds, ec)
		h.start(id)
		h.waitReady(id, 10*time.Second)
	}
	h.waitConverge("a", 3, 15*time.Second)

	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	h.waitUntil("key reaches every node", onEveryNode(trio, func(id string) error { return h.keyPresent(id, ak) }))

	client := h.s3Client("a", ak, sk)
	ctx := context.Background()
	payloads := map[string][]byte{}
	for i := range clusterBackupObjects {
		payload := make([]byte, 96*1024+i)
		if _, err := rand.Read(payload); err != nil {
			fatalf("%v", err)
		}
		key := fmt.Sprintf("backup/%02d", i)
		if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key), Body: bytes.NewReader(payload)}); err != nil {
			fatalf("put %s: %v", key, err)
		}
		payloads[key] = payload
	}

	dir := filepath.Join(h.root, "cluster-backup")
	h.mustAdmin("b", "backup", "create", dir, "--cluster")
	for _, id := range trio {
		if _, err := os.Stat(filepath.Join(dir, id, "manifest.json")); err != nil {
			fatalf("backup of %s: %v", id, err)
		}
	}

	deleted := "backup/00"
	if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(deleted)}); err != nil {
		fatalf("delete %s: %v", deleted, err)
	}
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String("after"), Body: bytes.NewReader([]byte("written after the backup"))}); err != nil {
		fatalf("put after the backup: %v", err)
	}
	laterKey, _ := h.createS3Key("a")

	h.stopAll()
	for _, id := range trio {
		if err := os.RemoveAll(h.nodes[id].dataDir); err != nil {
			fatalf("wipe %s: %v", id, err)
		}
	}
	if out, err := runBinary(h.binary, "backup", "restore", filepath.Join(dir, "b"), "-c", h.nodes["a"].cfgPath, "--yes"); err == nil {
		fatalf("restored the backup of b into a: %s", out)
	}
	for _, id := range trio {
		if out, err := runBinary(h.binary, "backup", "restore", filepath.Join(dir, id), "-c", h.nodes[id].cfgPath, "--yes"); err != nil {
			fatalf("restore %s: %v: %s", id, err, out)
		}
	}

	for _, id := range trio {
		h.start(id)
	}
	for _, id := range trio {
		if err := waitHTTP(h.adminURL(id)+"/status", 90*time.Second); err != nil {
			fatalf("restored node %s not ready: %v", id, err)
		}
	}
	h.waitConverge("a", 3, 30*time.Second)

	h.waitUntil("restored metadata checked", onEveryNode(trio, func(id string) error {
		if !nodeLogContains(h, id, "checked against the other owners: serving it again") {
			return errors.New("still checking restored object metadata")
		}
		return nil
	}))
	h.waitUntil("restored keys", onEveryNode(trio, func(id string) error {
		if err := h.keyPresent(id, ak); err != nil {
			return err
		}
		return h.keyAbsent(id, laterKey)
	}))
	for _, id := range trio {
		reader := h.s3Client(id, ak, sk)
		for key, payload := range payloads {
			got, err := reader.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key)})
			if err != nil {
				fatalf("get %s on %s after the restore: %v", key, id, err)
			}
			body, err := io.ReadAll(got.Body)
			got.Body.Close()
			if err != nil || !bytes.Equal(body, payload) {
				fatalf("%s on %s read %d bytes after the restore, err %v", key, id, len(body), err)
			}
		}
		if _, err := reader.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("testbucket"), Key: aws.String("after")}); err == nil {
			fatalf("an object written after the backup is back on %s", id)
		} else if !isNotFound(err) {
			fatalf("head after on %s: %v", id, err)
		}
	}
	fmt.Printf("CLUSTER-BACKUP OK (%d objects restored on 3 nodes, %s back, later writes gone)\n", len(payloads), deleted)
}

func isNotFound(err error) bool {
	var status interface{ HTTPStatusCode() int }
	return errors.As(err, &status) && status.HTTPStatusCode() == 404
}
