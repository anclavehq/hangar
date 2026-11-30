package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

const (
	KiB = 1 << 10
	MiB = 1 << 20

	contentSeeds = 10
)

var objectSizes = []int64{0, 1, 700, 4 * KiB, 60 * KiB, 127 * KiB, 128 * KiB, 128*KiB + 1, MiB, 4 * MiB, 4*MiB + 1, 6 * MiB}

var multipartLayouts = [][]int64{
	{5 * MiB, 4 * MiB},
	{5 * MiB, 5 * MiB, 3},
	{5*MiB + 17, 64 * KiB},
}

type opKind int

const (
	opPut opKind = iota
	opPutText
	opDelete
	opMultipart
	opCopy
)

var opWeights = []struct {
	kind   opKind
	weight int
}{
	{opPut, 40},
	{opPutText, 10},
	{opDelete, 15},
	{opMultipart, 15},
	{opCopy, 20},
}

type workload struct {
	cli     *s3.Client
	bucket  string
	model   *model
	keys    int
	killed  *atomic.Bool
	errMu   sync.Mutex
	errs    []error
	acked   atomic.Int64
	pending atomic.Int64
}

func (w *workload) recordAliveError(err error) {
	if w.killed.Load() {
		w.pending.Add(1)
		return
	}

	w.errMu.Lock()
	defer w.errMu.Unlock()
	w.errs = append(w.errs, err)
}

func (w *workload) takeErrors() []error {
	w.errMu.Lock()
	defer w.errMu.Unlock()

	errs := w.errs
	w.errs = nil
	return errs
}

func (w *workload) run(ctx context.Context, writers int, cycle int) {
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(cycle), uint64(writer)))
			for ctx.Err() == nil {
				if err := w.step(ctx, rng, writer); err != nil {
					w.recordAliveError(err)
					if w.killed.Load() {
						return
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

func (w *workload) keyFor(writer, slot int) string {
	return fmt.Sprintf("w%02d/key-%02d.bin", writer, slot)
}

func pickOp(rng *rand.Rand) opKind {
	total := 0
	for _, o := range opWeights {
		total += o.weight
	}
	n := rng.IntN(total)
	for _, o := range opWeights {
		if n < o.weight {
			return o.kind
		}
		n -= o.weight
	}
	return opPut
}

func (w *workload) step(ctx context.Context, rng *rand.Rand, writer int) error {
	key := w.keyFor(writer, rng.IntN(w.keys))

	switch pickOp(rng) {
	case opPutText:
		return w.put(ctx, key, harness.Content{Seed: uint64(rng.IntN(contentSeeds)), Size: objectSizes[rng.IntN(len(objectSizes))], Compressible: true})
	case opDelete:
		return w.delete(ctx, key)
	case opMultipart:
		return w.multipart(ctx, key, uint64(rng.IntN(contentSeeds)), multipartLayouts[rng.IntN(len(multipartLayouts))])
	case opCopy:
		return w.copy(ctx, w.keyFor(writer, rng.IntN(w.keys)), key)
	default:
		return w.put(ctx, key, harness.Content{Seed: uint64(rng.IntN(contentSeeds)), Size: objectSizes[rng.IntN(len(objectSizes))]})
	}
}

func (w *workload) put(ctx context.Context, key string, content harness.Content) error {
	body := content.Bytes()
	outcome := harness.SHA256Hex(body)

	w.model.begin(key, outcome, int64(len(body)))
	_, err := w.cli.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(w.bucket), Key: aws.String(key), Body: bytes.NewReader(body)})
	if err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}

	w.model.ack(key, outcome)
	w.acked.Add(1)
	return nil
}

func (w *workload) delete(ctx context.Context, key string) error {
	w.model.begin(key, absent, 0)
	_, err := w.cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(w.bucket), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}

	w.model.ack(key, absent)
	w.acked.Add(1)
	return nil
}

func (w *workload) multipart(ctx context.Context, key string, seed uint64, parts []int64) error {
	var total int64
	for _, p := range parts {
		total += p
	}
	body := harness.Content{Seed: seed, Size: total}.Bytes()
	outcome := harness.SHA256Hex(body)

	created, err := w.cli.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(w.bucket), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("create multipart %s: %w", key, err)
	}

	completed := make([]types.CompletedPart, len(parts))
	var offset int64
	for i, size := range parts {
		out, err := w.cli.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:     aws.String(w.bucket),
			Key:        aws.String(key),
			UploadId:   created.UploadId,
			PartNumber: aws.Int32(int32(i + 1)),
			Body:       bytes.NewReader(body[offset : offset+size]),
		})
		if err != nil {
			return fmt.Errorf("upload part %d of %s: %w", i+1, key, err)
		}
		completed[i] = types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(int32(i + 1))}
		offset += size
	}

	w.model.begin(key, outcome, total)
	_, err = w.cli.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(w.bucket),
		Key:             aws.String(key),
		UploadId:        created.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return fmt.Errorf("complete multipart %s: %w", key, err)
	}

	w.model.ack(key, outcome)
	w.acked.Add(1)
	return nil
}

func (w *workload) copy(ctx context.Context, src, dst string) error {
	outcome, ok := w.model.known(src)
	if !ok || outcome == absent || src == dst {
		return nil
	}

	w.model.begin(dst, outcome, w.model.size(outcome))
	_, err := w.cli.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(w.bucket),
		Key:        aws.String(dst),
		CopySource: aws.String(w.bucket + "/" + src),
	})
	if err != nil {
		return fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}

	w.model.ack(dst, outcome)
	w.acked.Add(1)
	return nil
}

func isNotFound(err error) bool {
	var nsk *types.NoSuchKey
	return errors.As(err, &nsk) || harness.HTTPStatus(err) == http.StatusNotFound
}
