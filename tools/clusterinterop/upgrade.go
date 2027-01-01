package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// joinRetryDelay leaves a node that looks for its seeds the time of at least one more attempt.
const joinRetryDelay = 6 * time.Second

// runScenarioUpgrade starts a cluster on HANGAR_OLD_BIN, the previous release, and moves it to
// HANGAR_BIN one node at a time while both keep serving.
func runScenarioUpgrade() {
	previous := os.Getenv("HANGAR_OLD_BIN")
	if previous == "" {
		fatalf("set HANGAR_OLD_BIN to a binary of the previous release")
	}

	h := newHarness("upgrade")
	defer h.cleanup()
	current := h.binary
	h.binary = previous

	ids := []string{"a", "b", "c"}
	seed := []string{fmt.Sprintf("127.0.0.1:%d", h.port(20))}
	h.addNode("a", h.port(0), h.port(10), h.port(20), nil)
	h.addNode("b", h.port(1), h.port(11), h.port(21), seed)
	h.addNode("c", h.port(2), h.port(12), h.port(22), seed)
	for _, id := range ids {
		h.start(id)
		h.waitReady(id, 5*time.Second)
	}
	waitAllConverge(h, ids)
	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")

	stored := map[string][]byte{}
	for _, upgraded := range ids {
		fmt.Printf("== upgrade %s ==\n", upgraded)
		h.stop(upgraded)
		h.binary = current
		h.start(upgraded)
		h.waitReady(upgraded, 8*time.Second)
		waitAllConverge(h, ids)

		for _, writer := range ids {
			key := fmt.Sprintf("after-%s/from-%s", upgraded, writer)
			body := bytes.Repeat([]byte(key), 4096)
			if _, err := h.s3Client(writer, ak, sk).PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key), Body: bytes.NewReader(body)}); err != nil {
				fatalf("put %s: %v", key, err)
			}
			stored[key] = body
		}
		for _, reader := range ids {
			for key, want := range stored {
				assertObject(h.s3Client(reader, ak, sk), reader, key, want)
			}
		}
	}

	h.binary = previous
	h.addNode("d", h.port(3), h.port(13), h.port(23), seed)
	h.start("d")
	h.binary = current
	h.stop("a")
	h.start("a")
	h.waitReady("a", 8*time.Second)
	waitAllConverge(h, ids)
	time.Sleep(joinRetryDelay)
	if status := clusterStatus(h, "a"); strings.Contains(status, `"id":"d"`) {
		fatalf("a node on the previous release joined the upgraded cluster: %s", status)
	}
	fmt.Println("UPGRADE OK (reads and writes on every node at each step, previous release refused at the end)")
}

func waitAllConverge(h *clusterHarness, ids []string) {
	for _, id := range ids {
		h.waitConverge(id, len(ids), 15*time.Second)
	}
}

func assertObject(client *s3.Client, node, key string, want []byte) {
	got, err := client.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key)})
	if err != nil {
		fatalf("get %s from %s: %v", key, node, err)
	}
	defer got.Body.Close()
	body, err := io.ReadAll(got.Body)
	if err != nil || !bytes.Equal(body, want) {
		fatalf("%s from %s: %d bytes, want %d (%v)", key, node, len(body), len(want), err)
	}
}

func clusterStatus(h *clusterHarness, id string) string {
	resp, err := http.Get(h.adminURL(id) + "/admin/cluster/status")
	if err != nil {
		fatalf("status of %s: %v", id, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		fatalf("status of %s: %s %v", id, resp.Status, err)
	}
	return string(body)
}
