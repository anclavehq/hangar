package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	sameKeyRounds  = 100
	sameKeyTaggers = 4
)

func sameKeyPayload(round int, node string) []byte {
	return []byte(fmt.Sprintf("round %d from %s", round, node))
}

type sameKeyRound struct {
	mu   sync.Mutex
	errs []error
}

func (r *sameKeyRound) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, err)
}

// runScenarioSameKey writes one key from three nodes at once: each round uploads on one node while
// the two others change its tags until the upload returns. A tag change must never bring back the
// content it read before the upload, and a versioned bucket must keep a version per upload.
func runScenarioSameKey() {
	h := newHarness("same-key")
	defer h.cleanup()
	h.startTrio()

	h.createBucket("a", "samekey")
	h.createBucket("a", "samekeyplain")
	ak, sk := h.createS3Key("a")
	time.Sleep(500 * time.Millisecond)

	clients := map[string]*s3.Client{}
	for _, id := range trio {
		clients[id] = h.s3Client(id, ak, sk)
	}
	ctx := context.Background()
	if _, err := clients["a"].PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket:                  aws.String("samekey"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	}); err != nil {
		fatalf("enable versioning: %v", err)
	}
	time.Sleep(time.Second)

	writeSameKey(clients, "samekeyplain")
	fmt.Printf("unversioned: %d rounds, every read returned the upload of its round\n", sameKeyRounds)
	uploads := writeSameKey(clients, "samekey")
	fmt.Printf("versioned: %d rounds, every read returned the upload of its round\n", sameKeyRounds)

	versions := 0
	paginator := s3.NewListObjectVersionsPaginator(clients["c"], &s3.ListObjectVersionsInput{Bucket: aws.String("samekey")})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			fatalf("list versions: %v", err)
		}
		versions += len(page.Versions)
	}
	if versions != uploads {
		fatalf("%d versions listed for %d uploads: concurrent uploads dropped versions", versions, uploads)
	}
	fmt.Printf("SAME-KEY OK (%d versions for %d uploads)\n", versions, uploads)
}

// writeSameKey runs the rounds on bucket and returns how many uploads succeeded.
func writeSameKey(clients map[string]*s3.Client, bucket string) int {
	ctx := context.Background()
	if _, err := clients["a"].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("hot"), Body: bytes.NewReader(sameKeyPayload(-1, "a"))}); err != nil {
		fatalf("%s: first put: %v", bucket, err)
	}

	uploads := 1
	for round := range sameKeyRounds {
		result := &sameKeyRound{}
		uploader := trio[round%len(trio)]
		body := sameKeyPayload(round, uploader)
		uploaded := make(chan struct{})
		var tagging sync.WaitGroup
		for tagger := range sameKeyTaggers {
			id := trio[(round+1+tagger%2)%len(trio)]
			tagging.Go(func() {
				for {
					select {
					case <-uploaded:
						return
					default:
					}
					_, err := clients[id].PutObjectTagging(ctx, &s3.PutObjectTaggingInput{
						Bucket:  aws.String(bucket),
						Key:     aws.String("hot"),
						Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("round"), Value: aws.String(fmt.Sprintf("%d-%d", round, tagger))}}},
					})
					if err != nil {
						result.fail(fmt.Errorf("tag on %s: %w", id, err))
						return
					}
				}
			})
		}
		_, err := clients[uploader].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("hot"), Body: bytes.NewReader(body)})
		close(uploaded)
		tagging.Wait()
		if err != nil {
			result.fail(fmt.Errorf("put on %s: %w", uploader, err))
		}
		if len(result.errs) > 0 {
			fatalf("%s round %d: %v", bucket, round, result.errs)
		}
		uploads++

		got, err := clients[trio[(round+2)%len(trio)]].GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("hot")})
		if err != nil {
			fatalf("round %d: get: %v", round, err)
		}
		read, err := io.ReadAll(got.Body)
		got.Body.Close()
		if err != nil {
			fatalf("round %d: read: %v", round, err)
		}
		if !bytes.Equal(read, body) {
			fatalf("%s round %d: the object reads %q, not the upload %q: a concurrent tag change brought back an older content", bucket, round, read, body)
		}
	}
	return uploads
}
