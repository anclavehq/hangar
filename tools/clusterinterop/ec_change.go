package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	ecChangeObjects = 20
	ecChangeWait    = time.Minute
)

var ecChangeNodes = []string{"a", "b", "c", "d"}

func (h *clusterHarness) addECChangeNode(i int, ec ecOpts) {
	var seeds []string
	if i > 0 {
		seeds = []string{fmt.Sprintf("127.0.0.1:%d", h.port(20))}
	}
	h.addNodeEC(ecChangeNodes[i], h.port(i), h.port(10+i), h.port(20+i), seeds, ec)
}

func (h *clusterHarness) clusterGeometry(id string) string {
	resp, err := http.Get(h.adminURL(id) + "/admin/cluster/status")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	for _, geometry := range []string{"2+1", "2+2"} {
		if strings.Contains(string(body), `"erasure_coding":"`+geometry+`"`) {
			return geometry
		}
	}
	return ""
}

// shardFiles counts the shard files of every node whose name carries geometry, an empty geometry
// counting the plain shards of the cluster's first geometry.
func (h *clusterHarness) shardFiles(geometry string) int {
	count := 0
	for _, id := range ecChangeNodes {
		_ = filepath.Walk(filepath.Join(h.nodes[id].dataDir, "chunks"), func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			if info.IsDir() && strings.HasPrefix(info.Name(), ".") {
				return filepath.SkipDir
			}
			if info.IsDir() || !strings.Contains(info.Name(), "_s") {
				return nil
			}
			named := strings.Contains(info.Name(), "_e")
			if (geometry == "" && !named) || (geometry != "" && strings.Contains(info.Name(), "_e"+geometry+"_s")) {
				count++
			}
			return nil
		})
	}
	return count
}

// runScenarioECChange moves a four-node cluster from erasure coding 2+1 to 2+2 by restarting each
// node with the new configuration. Every object stays readable on every node throughout, the
// cluster switches once the last node restarts, and anti-entropy leaves no 2+1 shard behind.
func runScenarioECChange() {
	h := newHarness("ec-change")
	defer h.cleanup()
	from, to := ecOpts{dataShards: 2, parityShards: 1}, ecOpts{dataShards: 2, parityShards: 2}
	for i := range ecChangeNodes {
		h.addECChangeNode(i, from)
		h.start(ecChangeNodes[i])
		h.waitReady(ecChangeNodes[i], 10*time.Second)
	}
	h.waitConverge("a", 4, 20*time.Second)

	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	time.Sleep(500 * time.Millisecond)

	payloads := map[string][]byte{}
	client := h.s3Client("a", ak, sk)
	for i := range ecChangeObjects {
		payload := make([]byte, 64*1024+i)
		if _, err := rand.Read(payload); err != nil {
			fatalf("%v", err)
		}
		key := fmt.Sprintf("ec-change/%02d", i)
		if _, err := client.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key), Body: bytes.NewReader(payload)}); err != nil {
			fatalf("put %s: %v", key, err)
		}
		payloads[key] = payload
	}
	checkAll := func(stage string) {
		for _, id := range ecChangeNodes {
			reader := h.s3Client(id, ak, sk)
			for key, payload := range payloads {
				got, err := reader.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key)})
				if err != nil {
					fatalf("%s: get %s on %s: %v", stage, key, id, err)
				}
				body, err := io.ReadAll(got.Body)
				got.Body.Close()
				if err != nil || !bytes.Equal(body, payload) {
					fatalf("%s: %s on %s read %d bytes, err %v", stage, key, id, len(body), err)
				}
			}
		}
	}
	checkAll("before the change")
	plainBefore := h.shardFiles("")

	for i, id := range ecChangeNodes {
		h.stop(id)
		h.addECChangeNode(i, to)
		h.start(id)
		h.waitReady(id, 60*time.Second)
		h.waitConverge(id, 4, 20*time.Second)
		if i < len(ecChangeNodes)-1 {
			if got := h.clusterGeometry("a"); got != "2+1" {
				fatalf("cluster switched to %q before every node was configured", got)
			}
		}
	}

	deadline := time.Now().Add(ecChangeWait)
	for h.clusterGeometry("a") != "2+2" {
		if time.Now().After(deadline) {
			fatalf("cluster still on %q %s after every node was configured with 2+2", h.clusterGeometry("a"), ecChangeWait)
		}
		time.Sleep(time.Second)
	}
	checkAll("after the switch")

	deadline = time.Now().Add(ecChangeWait)
	for h.shardFiles("") > 0 {
		if time.Now().After(deadline) {
			fatalf("%d shard files of 2+1 remain", h.shardFiles(""))
		}
		for _, id := range ecChangeNodes {
			resp, err := http.Post(h.adminURL(id)+"/admin/cluster/anti-entropy/run", "application/json", nil)
			if err == nil {
				resp.Body.Close()
			}
		}
	}
	checkAll("after anti-entropy")
	fmt.Printf("EC-CHANGE OK (%d shard files of 2+1 stored again as %d of 2+2)\n", plainBefore, h.shardFiles("2-2"))
}
