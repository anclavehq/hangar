package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	convergeTimeout = 30 * time.Second

	// downtime outlasts the 5-second best-effort push of releases before 0.18, so a change made
	// while a node is down cannot reach it when it restarts.
	downtime = 6 * time.Second

	// aloneTime outlasts the 30-second startup sync of releases before 0.18, so a node started
	// alone keeps its stale copy and hands it to the next node that starts.
	aloneTime = 32 * time.Second
)

var trio = []string{"a", "b", "c"}

func (h *clusterHarness) startTrio() {
	seed := []string{fmt.Sprintf("127.0.0.1:%d", h.port(20))}
	h.addNode("a", h.port(0), h.port(10), h.port(20), nil)
	h.addNode("b", h.port(1), h.port(11), h.port(21), seed)
	h.addNode("c", h.port(2), h.port(12), h.port(22), seed)
	for _, id := range trio {
		h.start(id)
		h.waitReady(id, 10*time.Second)
	}
	h.waitConverge("a", 3, 15*time.Second)
}

func (h *clusterHarness) restart(id string, wantAlive int) {
	h.start(id)
	if err := waitHTTP(h.adminURL(id)+"/status", 60*time.Second); err != nil {
		fatalf("node %s not ready: %v", id, err)
	}
	if err := waitCluster(h.adminURL(id), wantAlive, 15*time.Second); err != nil {
		fatalf("converge %s: %v", id, err)
	}
}

func (h *clusterHarness) admin(id string, args ...string) (string, error) {
	return runBinary(h.binary, append(args, "--server", h.adminURL(id))...)
}

func (h *clusterHarness) mustAdmin(id string, args ...string) string {
	out, err := h.admin(id, args...)
	if err != nil {
		fatalf("%s on %s: %v: %s", strings.Join(args, " "), id, err, out)
	}
	return out
}

func (h *clusterHarness) waitUntil(what string, check func() error) {
	deadline := time.Now().Add(convergeTimeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			fatalf("%s: %v", what, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func onEveryNode(ids []string, check func(id string) error) func() error {
	return func() error {
		for _, id := range ids {
			if err := check(id); err != nil {
				return fmt.Errorf("node %s: %w", id, err)
			}
		}
		return nil
	}
}

func (h *clusterHarness) keyPresent(id, accessKey string) error {
	if out, err := h.admin(id, "access-key", "get", accessKey, "-o", "json"); err != nil {
		return fmt.Errorf("access key %s missing: %s", accessKey, strings.TrimSpace(out))
	}
	return nil
}

func (h *clusterHarness) keyAbsent(id, accessKey string) error {
	if out, err := h.admin(id, "access-key", "get", accessKey, "-o", "json"); err == nil {
		return fmt.Errorf("access key %s still present: %s", accessKey, strings.TrimSpace(out))
	}
	return nil
}

func (h *clusterHarness) userAbsent(id, user string) error {
	if out, err := h.admin(id, "iam", "user", "get", user, "-o", "json"); err == nil {
		return fmt.Errorf("user %s still present: %s", user, strings.TrimSpace(out))
	}
	return nil
}

func (h *clusterHarness) s3Refused(id, accessKey, secretKey string) error {
	if _, err := h.s3Client(id, accessKey, secretKey).ListBuckets(context.Background(), &s3.ListBucketsInput{}); err == nil {
		return fmt.Errorf("S3 still accepts access key %s", accessKey)
	}
	return nil
}

func nodeLogContains(h *clusterHarness, id, text string) bool {
	data, err := os.ReadFile(h.nodes[id].logPath)
	return err == nil && bytes.Contains(data, []byte(text))
}

func runScenarioRevokeWhileDown() {
	h := newHarness("revoke")
	defer h.cleanup()
	h.startTrio()

	ak, sk := h.createS3Key("a")
	h.mustAdmin("a", "iam", "user", "create", "alice")
	h.waitUntil("key and user reach c", func() error {
		if err := h.keyPresent("c", ak); err != nil {
			return err
		}
		_, err := h.admin("c", "iam", "user", "get", "alice")
		return err
	})
	if _, err := h.s3Client("c", ak, sk).ListBuckets(context.Background(), &s3.ListBucketsInput{}); err != nil {
		fatalf("key refused on c before the revocation: %v", err)
	}

	h.stop("c")
	h.mustAdmin("a", "access-key", "delete", ak, "--yes")
	h.mustAdmin("a", "iam", "user", "delete", "alice", "--yes")
	h.waitUntil("revocations reach b", func() error {
		if err := h.keyAbsent("b", ak); err != nil {
			return err
		}
		return h.userAbsent("b", "alice")
	})
	time.Sleep(downtime)

	h.restart("c", 3)
	h.waitUntil("revocations reach every node", onEveryNode(trio, func(id string) error {
		if err := h.keyAbsent(id, ak); err != nil {
			return err
		}
		if err := h.userAbsent(id, "alice"); err != nil {
			return err
		}
		return h.s3Refused(id, ak, sk)
	}))

	h.stop("a")
	h.stop("b")
	if err := h.s3Refused("c", ak, sk); err != nil {
		fatalf("c alone: %v", err)
	}
	fmt.Println("REVOKE-WHILE-DOWN OK")
}

func runScenarioStaleRestore() {
	h := newHarness("stale")
	defer h.cleanup()
	h.startTrio()

	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	h.waitUntil("key reaches c", func() error { return h.keyPresent("c", ak) })

	h.stop("c")
	h.mustAdmin("a", "access-key", "update", ak, "--perm", "read")
	h.waitUntil("update reaches b", func() error {
		out, err := h.admin("b", "access-key", "get", ak, "-o", "json")
		if err != nil || strings.Contains(out, `"admin"`) {
			return fmt.Errorf("b still has the old key: %s", strings.TrimSpace(out))
		}
		return nil
	})
	h.stop("a")
	h.stop("b")
	time.Sleep(downtime)

	h.restart("c", 1)
	time.Sleep(aloneTime)
	h.restart("a", 2)
	h.restart("b", 3)

	readOnly := func(id string) error {
		out, err := h.admin(id, "access-key", "get", ak, "-o", "json")
		if err != nil {
			return fmt.Errorf("get key: %s", strings.TrimSpace(out))
		}
		if strings.Contains(out, `"admin"`) {
			return fmt.Errorf("key still has the admin permission: %s", strings.TrimSpace(out))
		}
		_, err = h.s3Client(id, ak, sk).PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String("denied-" + id), Body: bytes.NewReader([]byte("x"))})
		if err == nil {
			return errors.New("a read-only key could write")
		}
		return nil
	}
	h.waitUntil("narrowed key on every node", onEveryNode(trio, readOnly))

	for _, id := range trio {
		h.stop(id)
		h.restart(id, 3)
		if err := onEveryNode(trio, readOnly)(); err != nil {
			fatalf("after restarting %s: %v", id, err)
		}
	}
	fmt.Println("STALE-RESTORE OK")
}

func runScenarioCatchupLarge() {
	const created, aborted = 10500, 500

	h := newHarness("catchup-large")
	defer h.cleanup()
	h.startTrio()

	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	h.waitUntil("key reaches c", func() error { return h.keyPresent("c", ak) })
	h.stop("c")

	a := h.s3Client("a", ak, sk)
	uploads := make([]string, created)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= created {
					return
				}
				out, err := a.CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{Bucket: aws.String("testbucket"), Key: aws.String(fmt.Sprintf("large/%05d", i))})
				if err != nil {
					fatalf("create upload %d: %v", i, err)
				}
				uploads[i] = *out.UploadId
			}
		})
	}
	wg.Wait()
	for i := range aborted {
		if _, err := a.AbortMultipartUpload(context.Background(), &s3.AbortMultipartUploadInput{Bucket: aws.String("testbucket"), Key: aws.String(fmt.Sprintf("large/%05d", i)), UploadId: aws.String(uploads[i])}); err != nil {
			fatalf("abort upload %d: %v", i, err)
		}
	}
	fmt.Printf("wrote %d replicated records while c was down\n", created+aborted)

	start := time.Now()
	h.restart("c", 3)
	want := created - aborted
	h.waitUntil("uploads reach c", func() error {
		if got := countAllUploads(h.s3Client("c", ak, sk)); got != want {
			return fmt.Errorf("c lists %d uploads, want %d", got, want)
		}
		return nil
	})
	fmt.Printf("CATCHUP-LARGE OK (c converged on %d uploads %s after restart)\n", want, time.Since(start).Round(time.Millisecond))
}

func countAllUploads(cli *s3.Client) int {
	count := 0
	input := &s3.ListMultipartUploadsInput{Bucket: aws.String("testbucket")}
	for {
		out, err := cli.ListMultipartUploads(context.Background(), input)
		if err != nil {
			return -1
		}
		count += len(out.Uploads)
		if !aws.ToBool(out.IsTruncated) {
			return count
		}
		input.KeyMarker = out.NextKeyMarker
		input.UploadIdMarker = out.NextUploadIdMarker
	}
}

func runScenarioCatchupFloor() {
	h := newHarness("catchup-floor")
	h.clusterExtra = "log_retention = \"5s\"\n"
	defer h.cleanup()
	h.startTrio()

	h.createBucket("a", "testbucket")
	revoked, revokedSecret := h.createS3Key("a")
	h.waitUntil("key reaches c", func() error { return h.keyPresent("c", revoked) })

	h.stop("c")
	h.mustAdmin("a", "access-key", "delete", revoked, "--yes")
	added, _ := h.createS3Key("b")
	fmt.Println("waiting for the logs to truncate past c's cursor")
	time.Sleep(75 * time.Second)

	h.restart("c", 3)
	if err := h.s3Refused("c", revoked, revokedSecret); err != nil {
		fatalf("c served before its resync: %v", err)
	}
	if !nodeLogContains(h, "c", "waiting for a full resync") {
		fatalf("c did not block on a full resync after an absence longer than the log retention")
	}
	h.waitUntil("c converged", func() error {
		if err := h.keyAbsent("c", revoked); err != nil {
			return err
		}
		return h.keyPresent("c", added)
	})
	fmt.Println("CATCHUP-FLOOR OK")
}

func runScenarioBucketDeleteWhileDown() {
	h := newHarness("bucket-delete")
	defer h.cleanup()
	h.startTrio()

	h.createBucket("a", "doomed")
	ak, sk := h.createS3Key("a")
	a := h.s3Client("a", ak, sk)
	if _, err := a.PutBucketTagging(context.Background(), &s3.PutBucketTaggingInput{
		Bucket:  aws.String("doomed"),
		Tagging: &s3types.Tagging{TagSet: []s3types.Tag{{Key: aws.String("team"), Value: aws.String("ops")}}},
	}); err != nil {
		fatalf("tag bucket: %v", err)
	}
	h.waitUntil("bucket reaches c", func() error {
		_, err := h.s3Client("c", ak, sk).GetBucketTagging(context.Background(), &s3.GetBucketTaggingInput{Bucket: aws.String("doomed")})
		return err
	})

	h.stop("c")
	h.mustAdmin("a", "bucket", "delete", "doomed", "--force", "--yes")
	time.Sleep(downtime)
	h.restart("c", 3)

	h.waitUntil("bucket gone on every node", onEveryNode(trio, func(id string) error {
		cli := h.s3Client(id, ak, sk)
		if _, err := cli.HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("doomed")}); err == nil {
			return errors.New("bucket still exists")
		}
		if _, err := cli.GetBucketTagging(context.Background(), &s3.GetBucketTaggingInput{Bucket: aws.String("doomed")}); err == nil {
			return errors.New("bucket tagging still exists")
		}
		return nil
	}))
	fmt.Println("BUCKET-DELETE-WHILE-DOWN OK")
}

func runScenarioRestoreOldBackup() {
	h := newHarness("restore-old-backup")
	defer h.cleanup()
	h.startTrio()

	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	h.waitUntil("key reaches every node", onEveryNode(trio, func(id string) error { return h.keyPresent(id, ak) }))

	backup := filepath.Join(h.root, "a-backup")
	h.stop("a")
	if out, err := runBinary(h.binary, "backup", "create", backup, "-c", h.nodes["a"].cfgPath); err != nil {
		fatalf("back up a: %v: %s", err, out)
	}
	h.restart("a", 3)

	h.mustAdmin("b", "access-key", "delete", ak, "--yes")
	h.waitUntil("revocation reaches every node", onEveryNode(trio, func(id string) error { return h.keyAbsent(id, ak) }))

	h.stop("a")
	if err := os.RemoveAll(h.nodes["a"].dataDir); err != nil {
		fatalf("wipe a: %v", err)
	}
	if out, err := runBinary(h.binary, "backup", "restore", backup, "-c", h.nodes["a"].cfgPath, "--yes"); err != nil {
		fatalf("restore a: %v: %s", err, out)
	}
	h.restart("a", 3)
	if !nodeLogContains(h, "a", "restored from a backup: waiting for a full resync") {
		fatalf("the restored node did not resynchronise before serving")
	}

	revoked := func(id string) error {
		if err := h.keyAbsent(id, ak); err != nil {
			return err
		}
		return h.s3Refused(id, ak, sk)
	}
	h.waitUntil("revocation holds on every node", onEveryNode(trio, revoked))

	for _, id := range []string{"b", "c"} {
		h.stop(id)
		h.restart(id, 3)
	}
	if err := onEveryNode(trio, revoked)(); err != nil {
		fatalf("after restarting the peers: %v", err)
	}
	fmt.Println("RESTORE-OLD-BACKUP OK")
}
