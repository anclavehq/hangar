package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/sowahq/hangar/internal/storage"
)

func copySource(bucket, key string) string {
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return bucket + "/" + strings.Join(segments, "/")
}

func (e *Env) copy(bucket, srcKey, dstKey string) error {
	src := e.model.bucket(bucket).current(srcKey)
	if src == nil {
		return fmt.Errorf("copy source %s/%s is not in the model", bucket, srcKey)
	}

	out, err := e.s3.CopyObject(e.ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(bucket),
		Key:        aws.String(dstKey),
		CopySource: aws.String(copySource(bucket, srcKey)),
	})
	if err != nil {
		return fmt.Errorf("copy %s/%s to %s: %w", bucket, srcKey, dstKey, err)
	}

	state := &ObjectState{Spec: src.Spec, SHA256: src.SHA256}
	if out.CopyObjectResult != nil {
		state.ETag = aws.ToString(out.CopyObjectResult.ETag)
	}
	e.model.bucket(bucket).recordPut(dstKey, aws.ToString(out.VersionId), state)
	return nil
}

func (d *dataset) dupOf(bucket, key string) (ObjectSpec, error) {
	state := d.env.model.bucket(bucket).current(key)
	if state == nil {
		return ObjectSpec{}, fmt.Errorf("%s/%s is not in the model", bucket, key)
	}
	return ObjectSpec{Content: state.Spec.Content}, nil
}

func (d *dataset) seedHeadRound() error {
	env := d.env

	dupKeys := map[string]string{
		"new/dup-of-1m":          "sizes/1m",
		"new/dup-of-20m-single":  "sizes/20m-multipart",
		"new/inline-dup-of-100k": "sizes/100k",
		"new/dup-of-4k":          "sizes/4k",
	}
	for dst, src := range dupKeys {
		spec, err := d.dupOf(bucketPlain, src)
		if err != nil {
			return err
		}
		if _, err := env.put(bucketPlain, dst, spec); err != nil {
			return err
		}
	}

	ops := []putOp{
		{bucketPlain, "new/inline-one", ObjectSpec{Content: d.random(1)}},
		{bucketPlain, "double//slash.bin", ObjectSpec{Content: d.random(2 * KiB)}},
		{bucketPlain, "new/inline-128k", ObjectSpec{Content: d.random(storage.InlineMaxBytes)}},
		{bucketPlain, "new/inline-128k1", ObjectSpec{Content: d.random(storage.InlineMaxBytes + 1)}},
		{bucketPlain, "new/sp ace+(é)%41.txt", ObjectSpec{Content: d.text(5 * KiB), ContentType: "text/plain", Metadata: map[string]string{"round": "head"}, Tags: map[string]string{"stage": "head"}}},
		{bucketPlain, "new/multipart.bin", ObjectSpec{Content: d.random(10*MiB + 11), PartSizes: []int64{5 * MiB, 5*MiB + 11}}},
		{bucketPlain, "mutate/overwrite-me.bin", ObjectSpec{Content: d.random(3 * MiB)}},
		{bucketPlain, "http/new-upload.bin", ObjectSpec{Content: d.random(50 * KiB), ViaHTTPAPI: true}},
		{bucketPlain, "http/new-big.bin", ObjectSpec{Content: d.random(5 * MiB), ViaHTTPAPI: true}},
		{bucketVersioned, "doc.txt", ObjectSpec{Content: d.random(300 * KiB)}},
		{bucketVersioned, "gone.txt", ObjectSpec{Content: d.random(2 * KiB)}},
		{bucketGovernance, "g/new-in-head.bin", ObjectSpec{Content: d.random(40 * KiB)}},
		{bucketSSE, "sse-c/new.bin", ObjectSpec{Content: d.random(7 * MiB), SSE: sseCustomer, SSECKey: newSSECKey(d.seed + 5000)}},
		{bucketSSE, "sse-c/new-small.bin", ObjectSpec{Content: d.random(KiB), SSE: sseCustomer, SSECKey: newSSECKey(d.seed + 6000)}},
		{bucketSSE, "sse-s3/new-multipart.bin", ObjectSpec{Content: d.random(8 * MiB), PartSizes: []int64{5 * MiB, 3 * MiB}, SSE: sseS3}},
		{bucketConfigured, "cfg/new.bin", ObjectSpec{Content: d.random(60 * KiB)}},
	}
	if err := d.runPuts(ops); err != nil {
		return err
	}

	if err := env.delete(bucketPlain, "mutate/delete-me.bin"); err != nil {
		return err
	}
	if err := env.delete(bucketVersioned, "spec ial/ver+sion(1).txt"); err != nil {
		return err
	}

	oldest := env.model.bucket(bucketVersioned).Keys["pruned.txt"][0].ID
	if err := env.deleteVersion(bucketVersioned, "pruned.txt", oldest); err != nil {
		return err
	}

	if err := env.copy(bucketPlain, "sizes/5m1", "new/copy-of-5m1"); err != nil {
		return err
	}
	return env.copy(bucketPlain, "meta/rich.bin", "new/copy-of-rich.bin")
}

func (d *dataset) seedHeadUncompressedRound() error {
	env := d.env

	spec, err := d.dupOf(bucketPlain, "text/9m.txt")
	if err != nil {
		return err
	}

	ops := []putOp{
		{bucketPlain, "new2/dup-of-text-9m.txt", spec},
		{bucketPlain, "new2/text-3m.txt", ObjectSpec{Content: d.text(3 * MiB)}},
		{bucketPlain, "new/inline-128k", ObjectSpec{Content: d.random(64 * KiB)}},
		{bucketVersioned, "doc.txt", ObjectSpec{Content: d.text(700 * KiB)}},
	}
	if err := d.runPuts(ops); err != nil {
		return err
	}
	return env.delete(bucketPlain, "new/inline-one")
}
