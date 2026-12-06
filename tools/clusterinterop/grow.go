package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const growObjects = 200

func growKey(i int) string {
	return fmt.Sprintf("grow/%04d", i)
}

func growPayload(i int) []byte {
	return []byte(fmt.Sprintf("object %d written before the cluster grew", i))
}

func listAllKeys(cli *s3.Client, bucket string) (int, error) {
	count := 0
	paginator := s3.NewListObjectsV2Paginator(cli, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), MaxKeys: aws.Int32(37)})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(context.Background())
		if err != nil {
			return count, err
		}
		count += len(page.Contents)
	}
	return count, nil
}

func checkEveryObject(cli *s3.Client, bucket string, deleted map[int]bool) error {
	for i := range growObjects {
		got, err := cli.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(growKey(i))})
		if deleted[i] {
			if err == nil {
				got.Body.Close()
				return fmt.Errorf("%s was deleted but still reads", growKey(i))
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("get %s: %w", growKey(i), err)
		}
		body, err := io.ReadAll(got.Body)
		got.Body.Close()
		if err != nil || !bytes.Equal(body, growPayload(i)) {
			return fmt.Errorf("%s reads back %q, %v", growKey(i), body, err)
		}
	}
	return nil
}

// runScenarioGrow adds two nodes to a two-node cluster: the new nodes own metadata they do not
// hold yet, and every object must stay readable and listed from every node while they receive it.
func runScenarioGrow() {
	h := newHarness("grow")
	defer h.cleanup()
	seed := []string{fmt.Sprintf("127.0.0.1:%d", h.port(20))}
	h.addNode("a", h.port(0), h.port(10), h.port(20), nil)
	h.addNode("b", h.port(1), h.port(11), h.port(21), seed)
	h.start("a")
	h.waitReady("a", 5*time.Second)
	h.start("b")
	h.waitReady("b", 5*time.Second)
	h.waitConverge("a", 2, 5*time.Second)

	h.createBucket("a", "growbucket")
	ak, sk := h.createS3Key("a")
	time.Sleep(500 * time.Millisecond)

	a := h.s3Client("a", ak, sk)
	for i := range growObjects {
		if _, err := a.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String("growbucket"), Key: aws.String(growKey(i)), Body: bytes.NewReader(growPayload(i))}); err != nil {
			fatalf("put %s: %v", growKey(i), err)
		}
	}

	h.addNode("c", h.port(2), h.port(12), h.port(22), seed)
	h.addNode("d", h.port(3), h.port(13), h.port(23), seed)
	h.start("c")
	h.waitReady("c", 10*time.Second)
	h.start("d")
	h.waitReady("d", 10*time.Second)
	h.waitConverge("a", 4, 15*time.Second)
	fmt.Println("c and d joined")

	d := h.s3Client("d", ak, sk)
	if n, err := listAllKeys(d, "growbucket"); err != nil || n != growObjects {
		fatalf("list from d right after the join = %d, %v; want %d", n, err, growObjects)
	}
	if err := checkEveryObject(d, "growbucket", nil); err != nil {
		fatalf("read from d right after the join: %v", err)
	}
	fmt.Println("every object listed and read from d during the handoff")

	c := h.s3Client("c", ak, sk)
	deleted := map[int]bool{}
	for i := 0; i < growObjects; i += 4 {
		if _, err := c.DeleteObject(context.Background(), &s3.DeleteObjectInput{Bucket: aws.String("growbucket"), Key: aws.String(growKey(i))}); err != nil {
			fatalf("delete %s: %v", growKey(i), err)
		}
		deleted[i] = true
	}

	time.Sleep(45 * time.Second)
	for _, id := range []string{"a", "b", "c", "d"} {
		cli := h.s3Client(id, ak, sk)
		if n, err := listAllKeys(cli, "growbucket"); err != nil || n != growObjects-len(deleted) {
			fatalf("list from %s after the handoff = %d, %v; want %d", id, n, err, growObjects-len(deleted))
		}
		if err := checkEveryObject(cli, "growbucket", deleted); err != nil {
			fatalf("read from %s after the handoff: %v", id, err)
		}
	}
	fmt.Println("GROW OK")
}
