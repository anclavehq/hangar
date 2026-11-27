package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func main() {
	endpoint := envOr("S3_ENDPOINT", "http://localhost:9000")
	bucket := envOr("S3_BUCKET", "interop-bucket")
	ak := os.Getenv("S3_AK")
	sk := os.Getenv("S3_SK")
	if ak == "" || sk == "" {
		fmt.Fprintln(os.Stderr, "set S3_AK and S3_SK")
		os.Exit(2)
	}

	cfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(ak, sk, "")),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	cli := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})

	ctx := context.Background()
	fails := 0

	step := func(op string, err error, info string) {
		if err != nil {
			fmt.Printf("[FAIL] %-28s %v\n", op, err)
			fails++
			return
		}
		if info == "" {
			fmt.Printf("[ OK ] %s\n", op)
		} else {
			fmt.Printf("[ OK ] %-28s %s\n", op, info)
		}
	}

	lb, err := cli.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err == nil {
		step("ListBuckets", nil, fmt.Sprintf("count=%d", len(lb.Buckets)))
	} else {
		step("ListBuckets", err, "")
	}

	_, err = cli.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucket})
	step("HeadBucket", err, "")

	key := "interop/hello.txt"
	body := []byte("hello hangar interop")
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &bucket,
		Key:         &key,
		Body:        bytes.NewReader(body),
		ContentType: aws.String("text/plain"),
	})
	step("PutObject", err, "")

	h, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &key})
	if err == nil {
		step("HeadObject", nil, fmt.Sprintf("size=%d ct=%s etag=%s", aws.ToInt64(h.ContentLength), aws.ToString(h.ContentType), aws.ToString(h.ETag)))
	} else {
		step("HeadObject", err, "")
	}

	rawHeadRaw(ctx, endpoint, bucket, key, ak, sk)

	g, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key})
	if err == nil {
		b, _ := io.ReadAll(g.Body)
		_ = g.Body.Close()
		step("GetObject", nil, fmt.Sprintf("bodyOK=%v len=%d ct=%s", bytes.Equal(b, body), len(b), aws.ToString(g.ContentType)))
	} else {
		step("GetObject", err, "")
	}

	rng := "bytes=0-4"
	gr, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key, Range: &rng})
	if err == nil {
		b, _ := io.ReadAll(gr.Body)
		_ = gr.Body.Close()
		step("GetObject(Range)", nil, fmt.Sprintf("got=%q", string(b)))
	} else {
		step("GetObject(Range)", err, "")
	}

	lo, err := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: aws.String("interop/")})
	if err == nil {
		step("ListObjectsV2", nil, fmt.Sprintf("keyCount=%d", aws.ToInt32(lo.KeyCount)))
	} else {
		step("ListObjectsV2", err, "")
	}

	copyKey := "interop/hello-copy.txt"
	copySource := bucket + "/" + key
	_, err = cli.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     &bucket,
		Key:        &copyKey,
		CopySource: &copySource,
	})
	step("CopyObject", err, "")

	gc, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &copyKey})
	if err == nil {
		b, _ := io.ReadAll(gc.Body)
		_ = gc.Body.Close()
		step("GetObject(copy)", nil, fmt.Sprintf("bodyOK=%v", bytes.Equal(b, body)))
	} else {
		step("GetObject(copy)", err, "")
	}

	mpKey := "interop/mp-large.bin"
	mpData := make([]byte, 12*1024*1024)
	_, _ = rand.Read(mpData)
	uploader := manager.NewUploader(cli, func(u *manager.Uploader) {
		u.PartSize = 5 * 1024 * 1024
		u.Concurrency = 2
	})
	_, err = uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket: &bucket,
		Key:    &mpKey,
		Body:   bytes.NewReader(mpData),
	})
	step("Multipart Upload (12MiB)", err, "")

	if err == nil {
		hm, herr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &mpKey})
		if herr == nil {
			step("HeadObject(mp)", nil, fmt.Sprintf("size=%d etag=%s", aws.ToInt64(hm.ContentLength), aws.ToString(hm.ETag)))
		} else {
			step("HeadObject(mp)", herr, "")
		}
		gm, gerr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &mpKey})
		if gerr == nil {
			b, _ := io.ReadAll(gm.Body)
			_ = gm.Body.Close()
			h1 := sha256.Sum256(mpData)
			h2 := sha256.Sum256(b)
			step("GetObject(mp)", nil, fmt.Sprintf("len=%d sha256OK=%v", len(b), h1 == h2))
		} else {
			step("GetObject(mp)", gerr, "")
		}

		partSize := int64(5 * 1024 * 1024)
		ranges := [][2]int64{
			{4*1024*1024 + 10, 4*1024*1024 + 99},
			{partSize + 10, partSize + 4096},
			{partSize - 100, partSize + 100},
			{2*partSize + 1, int64(len(mpData)) - 1},
		}
		for _, r := range ranges {
			op := fmt.Sprintf("GetObject(mp Range %d-%d)", r[0], r[1])
			spec := fmt.Sprintf("bytes=%d-%d", r[0], r[1])
			gr, rerr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &mpKey, Range: &spec})
			if rerr != nil {
				step(op, rerr, "")
				continue
			}
			b, _ := io.ReadAll(gr.Body)
			_ = gr.Body.Close()
			if !bytes.Equal(b, mpData[r[0]:r[1]+1]) {
				step(op, fmt.Errorf("wrong bytes (len=%d)", len(b)), "")
				continue
			}
			step(op, nil, "bytesOK")
		}

		hp, hperr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &mpKey, PartNumber: aws.Int32(2)})
		switch {
		case hperr != nil:
			step("HeadObject(mp partNumber=2)", hperr, "")
		case aws.ToInt64(hp.ContentLength) != partSize || aws.ToInt32(hp.PartsCount) != 3:
			step("HeadObject(mp partNumber=2)", fmt.Errorf("size=%d parts=%d", aws.ToInt64(hp.ContentLength), aws.ToInt32(hp.PartsCount)), "")
		default:
			step("HeadObject(mp partNumber=2)", nil, fmt.Sprintf("size=%d parts=%d", aws.ToInt64(hp.ContentLength), aws.ToInt32(hp.PartsCount)))
		}

		headRange := "bytes=100-199"
		hr, hrerr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &mpKey, Range: &headRange})
		switch {
		case hrerr != nil:
			step("HeadObject(mp Range)", hrerr, "")
		case aws.ToInt64(hr.ContentLength) != 100 || aws.ToString(hr.ContentRange) != fmt.Sprintf("bytes 100-199/%d", len(mpData)):
			step("HeadObject(mp Range)", fmt.Errorf("size=%d range=%q", aws.ToInt64(hr.ContentLength), aws.ToString(hr.ContentRange)), "")
		default:
			step("HeadObject(mp Range)", nil, aws.ToString(hr.ContentRange))
		}

		gp, perr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &mpKey, PartNumber: aws.Int32(2)})
		if perr != nil {
			step("GetObject(mp partNumber=2)", perr, "")
		} else {
			b, _ := io.ReadAll(gp.Body)
			_ = gp.Body.Close()
			if !bytes.Equal(b, mpData[partSize:2*partSize]) {
				step("GetObject(mp partNumber=2)", fmt.Errorf("wrong bytes (len=%d)", len(b)), "")
			} else {
				step("GetObject(mp partNumber=2)", nil, "bytesOK")
			}
		}
	}

	ckKey := "interop/checksum.txt"
	ckBody := []byte("checksum verified payload")
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:            &bucket,
		Key:               &ckKey,
		Body:              bytes.NewReader(ckBody),
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
	})
	step("PutObject(ChecksumCRC32)", err, "")

	_, err = cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:            &bucket,
		Key:               &ckKey,
		Body:              bytes.NewReader(ckBody),
		ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
	})
	step("PutObject(ChecksumSHA256)", err, "")

	_, err = cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        &bucket,
		Key:           aws.String("interop/checksum-bad.txt"),
		Body:          bytes.NewReader(ckBody),
		ChecksumCRC32: aws.String("AAAAAA=="),
	})
	if err == nil {
		step("PutObject(bad CRC32)", fmt.Errorf("mismatching checksum accepted"), "")
	} else if !strings.Contains(err.Error(), "BadDigest") {
		step("PutObject(bad CRC32)", fmt.Errorf("unexpected error: %v", err), "")
	} else {
		step("PutObject(bad CRC32)", nil, "BadDigest as expected")
	}

	initKey := "interop/mp-abort.bin"
	cmu, err := cli.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &bucket, Key: &initKey})
	step("CreateMultipartUpload", err, "")
	if err == nil {
		lmu, lerr := cli.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: &bucket})
		if lerr == nil {
			step("ListMultipartUploads", nil, fmt.Sprintf("uploads=%d", len(lmu.Uploads)))
		} else {
			step("ListMultipartUploads", lerr, "")
		}
		_, aerr := cli.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
			Bucket:   &bucket,
			Key:      &initKey,
			UploadId: cmu.UploadId,
		})
		step("AbortMultipartUpload", aerr, "")
	}

	presign := s3.NewPresignClient(cli)
	pg, err := presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key}, func(o *s3.PresignOptions) {
		o.Expires = 5 * time.Minute
	})
	if err == nil {
		resp, gerr := http.Get(pg.URL)
		if gerr != nil {
			step("Presigned GET", gerr, "")
		} else {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				step("Presigned GET", fmt.Errorf("status=%d body=%q", resp.StatusCode, string(b)), "")
			} else {
				step("Presigned GET", nil, fmt.Sprintf("bodyOK=%v", bytes.Equal(b, body)))
			}
		}
	} else {
		step("Presigned GET", err, "")
	}

	putKey := "interop/presigned-put.txt"
	putBody := []byte("uploaded via presigned PUT")
	pp, err := presign.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &putKey}, func(o *s3.PresignOptions) {
		o.Expires = 5 * time.Minute
	})
	if err == nil {
		req, _ := http.NewRequest("PUT", pp.URL, bytes.NewReader(putBody))
		req.ContentLength = int64(len(putBody))
		resp, perr := http.DefaultClient.Do(req)
		if perr != nil {
			step("Presigned PUT", perr, "")
		} else {
			rb, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				step("Presigned PUT", fmt.Errorf("status=%d body=%q", resp.StatusCode, string(rb)), "")
			} else {
				step("Presigned PUT", nil, fmt.Sprintf("status=%d", resp.StatusCode))
			}
		}
	} else {
		step("Presigned PUT", err, "")
	}

	delOut, err := cli.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: &bucket,
		Delete: &types.Delete{
			Objects: []types.ObjectIdentifier{
				{Key: aws.String(key)},
				{Key: aws.String(copyKey)},
				{Key: aws.String(mpKey)},
				{Key: aws.String(putKey)},
				{Key: aws.String("interop/does-not-exist.txt")},
			},
			Quiet: aws.Bool(false),
		},
	})
	if err == nil {
		step("DeleteObjects", nil, fmt.Sprintf("deleted=%d errors=%d", len(delOut.Deleted), len(delOut.Errors)))
	} else {
		step("DeleteObjects", err, "")
	}

	_, err = cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &key})
	if err != nil {
		step("HeadObject(after batch delete)", nil, "404 as expected")
	} else {
		step("HeadObject(after batch delete)", fmt.Errorf("object still exists"), "")
	}

	runSSETests(ctx, cli, bucket, &fails, step)
	runNewFeatureTests(ctx, cli, bucket, ak, sk, endpoint, &fails, step)
	runEdgeCaseTests(ctx, cli, bucket, &fails, step)
	runObjectSemanticsTests(ctx, cli, step)
	runKeyEncodingTests(ctx, cli, bucket, step)
	runMultipartLimitTests(ctx, cli, bucket, step)

	if fails > 0 {
		fmt.Printf("\n%d FAIL\n", fails)
		os.Exit(1)
	}
	fmt.Println("\nALL OK")
}

func runSSETests(ctx context.Context, cli *s3.Client, bucket string, fails *int, step func(string, error, string)) {
	sseKey := "interop/sse-s3.bin"
	sseBody := []byte("hello SSE-S3 content")

	_, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:               &bucket,
		Key:                  &sseKey,
		Body:                 bytes.NewReader(sseBody),
		ServerSideEncryption: types.ServerSideEncryptionAes256,
	})
	step("Put SSE-S3", err, "")

	if err == nil {
		hg, herr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &sseKey})
		if herr == nil {
			step("Head SSE-S3", nil, fmt.Sprintf("sse=%s", string(hg.ServerSideEncryption)))
		} else {
			step("Head SSE-S3", herr, "")
		}

		gg, gerr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &sseKey})
		if gerr == nil {
			b, _ := io.ReadAll(gg.Body)
			_ = gg.Body.Close()
			step("Get SSE-S3", nil, fmt.Sprintf("bodyOK=%v sse=%s", bytes.Equal(b, sseBody), string(gg.ServerSideEncryption)))
		} else {
			step("Get SSE-S3", gerr, "")
		}

		_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &sseKey})
	}

	cKey := make([]byte, 32)
	_, _ = rand.Read(cKey)
	cKeyB64 := base64.StdEncoding.EncodeToString(cKey)
	cMD5sum := md5.Sum(cKey)
	cMD5 := base64.StdEncoding.EncodeToString(cMD5sum[:])

	scKey := "interop/sse-c.bin"
	scBody := []byte("hello SSE-C content")

	_, err = cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:               &bucket,
		Key:                  &scKey,
		Body:                 bytes.NewReader(scBody),
		SSECustomerAlgorithm: aws.String("AES256"),
		SSECustomerKey:       aws.String(cKeyB64),
		SSECustomerKeyMD5:    aws.String(cMD5),
	})
	step("Put SSE-C", err, "")

	if err == nil {
		gg, gerr := cli.GetObject(ctx, &s3.GetObjectInput{
			Bucket:               &bucket,
			Key:                  &scKey,
			SSECustomerAlgorithm: aws.String("AES256"),
			SSECustomerKey:       aws.String(cKeyB64),
			SSECustomerKeyMD5:    aws.String(cMD5),
		})
		if gerr == nil {
			b, _ := io.ReadAll(gg.Body)
			_ = gg.Body.Close()
			step("Get SSE-C", nil, fmt.Sprintf("bodyOK=%v", bytes.Equal(b, scBody)))
		} else {
			step("Get SSE-C", gerr, "")
		}

		_, gerrMissing := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &scKey})
		if gerrMissing != nil {
			step("Get SSE-C(missing hdrs)", nil, "rejected as expected")
		} else {
			step("Get SSE-C(missing hdrs)", fmt.Errorf("missing hdrs accepted"), "")
		}

		wrongKey := make([]byte, 32)
		_, _ = rand.Read(wrongKey)
		wrongB64 := base64.StdEncoding.EncodeToString(wrongKey)
		wrongMD5sum := md5.Sum(wrongKey)
		wrongMD5 := base64.StdEncoding.EncodeToString(wrongMD5sum[:])
		_, gerrWrong := cli.GetObject(ctx, &s3.GetObjectInput{
			Bucket:               &bucket,
			Key:                  &scKey,
			SSECustomerAlgorithm: aws.String("AES256"),
			SSECustomerKey:       aws.String(wrongB64),
			SSECustomerKeyMD5:    aws.String(wrongMD5),
		})
		if gerrWrong != nil {
			step("Get SSE-C(wrong key)", nil, "rejected as expected")
		} else {
			step("Get SSE-C(wrong key)", fmt.Errorf("wrong key accepted"), "")
		}

		_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &scKey})
	}
}

func isPreconditionFailed(err error) bool {
	var respErr *awshttp.ResponseError
	return errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusPreconditionFailed
}

func readObject(ctx context.Context, cli *s3.Client, bucket, key, versionID string) (string, error) {
	in := &s3.GetObjectInput{Bucket: &bucket, Key: &key}
	if versionID != "" {
		in.VersionId = &versionID
	}
	out, err := cli.GetObject(ctx, in)
	if err != nil {
		return "", err
	}
	defer out.Body.Close()
	b, err := io.ReadAll(out.Body)
	return string(b), err
}

func runObjectSemanticsTests(ctx context.Context, cli *s3.Client, step func(string, error, string)) {
	bucket := "interop-semantics"
	if _, err := cli.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &bucket}); err != nil {
		step("CreateBucket(semantics)", err, "")
		return
	}

	metaKey := "meta/src.txt"
	_, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &bucket, Key: &metaKey, Body: bytes.NewReader([]byte("meta")),
		Metadata:           map[string]string{"owner": "ops"},
		ContentDisposition: aws.String("attachment"),
		ContentLanguage:    aws.String("fr"),
	})
	if err == nil {
		h, herr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &metaKey})
		switch {
		case herr != nil:
			err = herr
		case h.Metadata["owner"] != "ops" || aws.ToString(h.ContentDisposition) != "attachment" || aws.ToString(h.ContentLanguage) != "fr":
			err = fmt.Errorf("metadata=%v disposition=%q language=%q", h.Metadata, aws.ToString(h.ContentDisposition), aws.ToString(h.ContentLanguage))
		}
	}
	step("UserMetadata round-trip", err, "")

	directives := []struct {
		directive types.MetadataDirective
		want      map[string]string
	}{
		{directive: types.MetadataDirectiveCopy, want: map[string]string{"owner": "ops"}},
		{directive: types.MetadataDirectiveReplace, want: map[string]string{"owner": "dev"}},
	}
	for _, d := range directives {
		dst := "meta/copy-" + strings.ToLower(string(d.directive)) + ".txt"
		_, err := cli.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket: &bucket, Key: &dst, CopySource: aws.String(bucket + "/" + metaKey),
			MetadataDirective: d.directive, Metadata: map[string]string{"owner": "dev"},
		})
		if err == nil {
			h, herr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &dst})
			switch {
			case herr != nil:
				err = herr
			case h.Metadata["owner"] != d.want["owner"]:
				err = fmt.Errorf("owner=%q want %q", h.Metadata["owner"], d.want["owner"])
			}
		}
		step("CopyObject(metadata "+string(d.directive)+")", err, "")
	}

	lockKey := "cond/terraform.tflock"
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &lockKey, Body: bytes.NewReader([]byte("a")), IfNoneMatch: aws.String("*")})
	if err == nil {
		_, second := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &lockKey, Body: bytes.NewReader([]byte("b")), IfNoneMatch: aws.String("*")})
		if !isPreconditionFailed(second) {
			err = fmt.Errorf("second If-None-Match PUT: %v (want 412)", second)
		}
	}
	step("If-None-Match(*) conflict", err, "")

	_, err = cli.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: &bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	if err != nil {
		step("PutBucketVersioning(Enabled)", err, "")
		return
	}

	undeleteKey := "ver/undelete.txt"
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &undeleteKey, Body: bytes.NewReader([]byte("keep"))})
	if err == nil {
		var del *s3.DeleteObjectOutput
		del, err = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &undeleteKey})
		if err == nil {
			_, err = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &undeleteKey, VersionId: del.VersionId})
		}
		if err == nil {
			got, gerr := readObject(ctx, cli, bucket, undeleteKey, "")
			if gerr != nil || got != "keep" {
				err = fmt.Errorf("after removing delete marker got=%q err=%v", got, gerr)
			}
		}
	}
	step("Undelete(remove delete marker)", err, "")

	nullKey := "ver/suspended.txt"
	var enabledVersion string
	put, err := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &nullKey, Body: bytes.NewReader([]byte("enabled"))})
	if err == nil {
		enabledVersion = aws.ToString(put.VersionId)
		_, err = cli.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: &bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusSuspended}})
	}
	for _, body := range []string{"null-1", "null-2"} {
		if err == nil {
			_, err = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &nullKey, Body: bytes.NewReader([]byte(body))})
		}
	}
	if err == nil {
		lv, lerr := cli.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: &bucket, Prefix: &nullKey})
		ids := map[string]bool{}
		if lerr == nil {
			for _, v := range lv.Versions {
				ids[aws.ToString(v.VersionId)] = aws.ToBool(v.IsLatest)
			}
		}
		nullBody, nerr := readObject(ctx, cli, bucket, nullKey, "null")
		oldBody, oerr := readObject(ctx, cli, bucket, nullKey, enabledVersion)
		switch {
		case lerr != nil:
			err = lerr
		case len(ids) != 2 || !ids["null"] || ids[enabledVersion]:
			err = fmt.Errorf("versions=%v want latest null plus %s", ids, enabledVersion)
		case nerr != nil || nullBody != "null-2":
			err = fmt.Errorf("null version=%q err=%v", nullBody, nerr)
		case oerr != nil || oldBody != "enabled":
			err = fmt.Errorf("enabled-era version=%q err=%v", oldBody, oerr)
		}
	}
	step("Suspended versioning(null version)", err, "")
}

func multipartNew(buf *bytes.Buffer) *multipart.Writer {
	return multipart.NewWriter(buf)
}

func runNewFeatureTests(ctx context.Context, cli *s3.Client, bucket, ak, sk, endpoint string, fails *int, step func(string, error, string)) {
	// Bucket versioning XML
	_, err := cli.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket:                  &bucket,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	})
	step("PutBucketVersioning", err, "")
	gv, err := cli.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &bucket})
	if err == nil {
		step("GetBucketVersioning", nil, fmt.Sprintf("status=%s", string(gv.Status)))
	} else {
		step("GetBucketVersioning", err, "")
	}

	// Conditional headers
	condKey := "interop/cond.bin"
	pr, err := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &condKey, Body: bytes.NewReader([]byte("v1"))})
	if err == nil {
		etag := aws.ToString(pr.ETag)
		_, gErr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &condKey, IfMatch: &etag})
		step("GetObject(If-Match ok)", gErr, "")
		bogus := `"deadbeef"`
		_, gErr = cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &condKey, IfMatch: &bogus})
		if gErr != nil {
			step("GetObject(If-Match fail)", nil, "412 as expected")
		} else {
			step("GetObject(If-Match fail)", fmt.Errorf("accepted bad If-Match"), "")
		}
		star := "*"
		_, pErr := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &condKey, Body: bytes.NewReader([]byte("v2")), IfNoneMatch: &star})
		if pErr != nil {
			step("PutObject(If-None-Match: *)", nil, "412 as expected (object exists)")
		} else {
			step("PutObject(If-None-Match: *)", fmt.Errorf("overwrote existing"), "")
		}
	}

	// Bucket tagging
	_, err = cli.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket: &bucket,
		Tagging: &types.Tagging{
			TagSet: []types.Tag{
				{Key: aws.String("env"), Value: aws.String("prod")},
				{Key: aws.String("team"), Value: aws.String("platform")},
			},
		},
	})
	step("PutBucketTagging", err, "")
	bt, err := cli.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: &bucket})
	if err == nil {
		step("GetBucketTagging", nil, fmt.Sprintf("tags=%d", len(bt.TagSet)))
	} else {
		step("GetBucketTagging", err, "")
	}
	_, err = cli.DeleteBucketTagging(ctx, &s3.DeleteBucketTaggingInput{Bucket: &bucket})
	step("DeleteBucketTagging", err, "")

	// Object tagging via x-amz-tagging header
	tagKey := "interop/tagged.bin"
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket:  &bucket,
		Key:     &tagKey,
		Body:    bytes.NewReader([]byte("tagged")),
		Tagging: aws.String("a=1&b=2"),
	})
	step("PutObject(x-amz-tagging)", err, "")
	ot, err := cli.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: &bucket, Key: &tagKey})
	if err == nil {
		step("GetObjectTagging", nil, fmt.Sprintf("tags=%d", len(ot.TagSet)))
	} else {
		step("GetObjectTagging", err, "")
	}
	hot, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &tagKey})
	if err == nil {
		step("HeadObject(tagging-count)", nil, fmt.Sprintf("count=%d", aws.ToInt32(hot.TagCount)))
	} else {
		step("HeadObject(tagging-count)", err, "")
	}
	_, err = cli.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{
		Bucket: &bucket, Key: &tagKey,
		Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("only"), Value: aws.String("one")}}},
	})
	step("PutObjectTagging", err, "")
	ot2, err := cli.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: &bucket, Key: &tagKey})
	if err == nil {
		got := "none"
		if len(ot2.TagSet) > 0 {
			got = aws.ToString(ot2.TagSet[0].Key)
		}
		step("GetObjectTagging(after replace)", nil, fmt.Sprintf("tags=%d first=%s", len(ot2.TagSet), got))
	} else {
		step("GetObjectTagging(after replace)", err, "")
	}
	_, err = cli.DeleteObjectTagging(ctx, &s3.DeleteObjectTaggingInput{Bucket: &bucket, Key: &tagKey})
	step("DeleteObjectTagging", err, "")

	// ListObjectVersions
	lov, err := cli.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: &bucket, Prefix: aws.String("interop/cond")})
	if err == nil {
		step("ListObjectVersions", nil, fmt.Sprintf("versions=%d markers=%d", len(lov.Versions), len(lov.DeleteMarkers)))
	} else {
		step("ListObjectVersions", err, "")
	}

	// ListObjects v1
	lo1, err := cli.ListObjects(ctx, &s3.ListObjectsInput{Bucket: &bucket, Prefix: aws.String("interop/")})
	if err == nil {
		step("ListObjects (v1)", nil, fmt.Sprintf("contents=%d", len(lo1.Contents)))
	} else {
		step("ListObjects (v1)", err, "")
	}

	// GetObjectAttributes
	attr, err := cli.GetObjectAttributes(ctx, &s3.GetObjectAttributesInput{
		Bucket:           &bucket,
		Key:              &tagKey,
		ObjectAttributes: []types.ObjectAttributes{types.ObjectAttributesEtag, types.ObjectAttributesObjectSize, types.ObjectAttributesStorageClass},
	})
	if err == nil {
		step("GetObjectAttributes", nil, fmt.Sprintf("size=%d storage=%s", aws.ToInt64(attr.ObjectSize), string(attr.StorageClass)))
	} else {
		step("GetObjectAttributes", err, "")
	}

	// UploadPartCopy
	srcKey := "interop/upc-src.bin"
	srcData := make([]byte, 6*1024*1024)
	_, _ = rand.Read(srcData)
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &srcKey, Body: bytes.NewReader(srcData)})
	if err == nil {
		dstKey := "interop/upc-dst.bin"
		cmu, cerr := cli.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &bucket, Key: &dstKey})
		if cerr == nil {
			copySrc := bucket + "/" + srcKey
			rng := "bytes=0-1048575"
			_, upErr := cli.UploadPartCopy(ctx, &s3.UploadPartCopyInput{
				Bucket:          &bucket,
				Key:             &dstKey,
				PartNumber:      aws.Int32(1),
				UploadId:        cmu.UploadId,
				CopySource:      &copySrc,
				CopySourceRange: &rng,
			})
			step("UploadPartCopy(ranged)", upErr, "")
			_, _ = cli.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &bucket, Key: &dstKey, UploadId: cmu.UploadId})
		} else {
			step("UploadPartCopy(init)", cerr, "")
		}
		_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &srcKey})
	}

	// POST policy via SDK presigner
	postKey := "interop/post-${filename}"
	pc := s3.NewPresignClient(cli)
	pp, err := pc.PresignPostObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &postKey})
	if err == nil {
		var buf bytes.Buffer
		mw := multipartNew(&buf)
		for k, v := range pp.Values {
			_ = mw.WriteField(k, v)
		}
		fw, _ := mw.CreateFormFile("file", "post-upload.bin")
		_, _ = fw.Write([]byte("via POST"))
		mw.Close()
		req, _ := http.NewRequest("POST", pp.URL, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, perr := http.DefaultClient.Do(req)
		if perr != nil {
			step("POST policy (SDK presigner)", perr, "")
		} else {
			rb, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				step("POST policy (SDK presigner)", fmt.Errorf("status=%d body=%s", resp.StatusCode, rb), "")
			} else {
				step("POST policy (SDK presigner)", nil, fmt.Sprintf("status=%d", resp.StatusCode))
			}
		}
	} else {
		step("POST policy (SDK presigner)", err, "")
	}

	// GetBucketLocation
	loc, err := cli.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: &bucket})
	if err == nil {
		step("GetBucketLocation", nil, fmt.Sprintf("constraint=%q", string(loc.LocationConstraint)))
	} else {
		step("GetBucketLocation", err, "")
	}

	// Copy with source-if-match precondition
	condSrc := "interop/copy-src.bin"
	cpr, _ := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &condSrc, Body: bytes.NewReader([]byte("cp"))})
	if cpr != nil && cpr.ETag != nil {
		etag := aws.ToString(cpr.ETag)
		copyDst := "interop/copy-dst.bin"
		copySrc := bucket + "/" + condSrc
		_, err = cli.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket: &bucket, Key: &copyDst, CopySource: &copySrc,
			CopySourceIfMatch: &etag,
		})
		step("CopyObject(source-if-match ok)", err, "")

		bogus := `"deadbeef"`
		_, err = cli.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket: &bucket, Key: aws.String("interop/copy-dst-fail.bin"), CopySource: &copySrc,
			CopySourceIfMatch: &bogus,
		})
		if err != nil {
			step("CopyObject(source-if-match fail)", nil, "412 as expected")
		} else {
			step("CopyObject(source-if-match fail)", fmt.Errorf("accepted bad if-match"), "")
		}
		_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &copyDst})
		_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &condSrc})
	}

	// ACL stubs
	_, err = cli.GetBucketAcl(ctx, &s3.GetBucketAclInput{Bucket: &bucket})
	step("GetBucketAcl(stub)", err, "")
	_, err = cli.GetBucketLogging(ctx, &s3.GetBucketLoggingInput{Bucket: &bucket})
	step("GetBucketLogging(stub)", err, "")
	_, err = cli.GetBucketNotificationConfiguration(ctx, &s3.GetBucketNotificationConfigurationInput{Bucket: &bucket})
	step("GetBucketNotification(stub)", err, "")
	_, err = cli.GetBucketRequestPayment(ctx, &s3.GetBucketRequestPaymentInput{Bucket: &bucket})
	step("GetBucketRequestPayment(stub)", err, "")
	_, err = cli.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: &bucket})
	if err != nil {
		step("GetBucketPolicy(404 stub)", nil, "404 as expected")
	} else {
		step("GetBucketPolicy(404 stub)", fmt.Errorf("expected 404"), "")
	}

	// cleanup
	_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &condKey})
	_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &tagKey})
}

func runEdgeCaseTests(ctx context.Context, cli *s3.Client, bucket string, fails *int, step func(string, error, string)) {
	// Range tail (bytes=-N)
	tailKey := "edge/tail.bin"
	tailBody := []byte("abcdefghijklmnop")
	_, _ = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &tailKey, Body: bytes.NewReader(tailBody)})
	rng := "bytes=-4"
	gr, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &tailKey, Range: &rng})
	if err == nil {
		b, _ := io.ReadAll(gr.Body)
		_ = gr.Body.Close()
		if string(b) == "mnop" {
			step("Range(tail bytes=-4)", nil, fmt.Sprintf("got=%q", b))
		} else {
			step("Range(tail bytes=-4)", fmt.Errorf("got %q want mnop", b), "")
		}
	} else {
		step("Range(tail bytes=-4)", err, "")
	}

	// Range out-of-bounds → 416
	rngBad := "bytes=9999-99999"
	_, err = cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &tailKey, Range: &rngBad})
	if err != nil {
		step("Range(out-of-bounds)", nil, "416 as expected")
	} else {
		step("Range(out-of-bounds)", fmt.Errorf("accepted oob range"), "")
	}

	// ListObjects v1 with delimiter
	for _, k := range []string{"docs/a", "docs/b", "img/c"} {
		_, _ = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: aws.String("edge/" + k), Body: bytes.NewReader([]byte("x"))})
	}
	lod, err := cli.ListObjects(ctx, &s3.ListObjectsInput{Bucket: &bucket, Prefix: aws.String("edge/"), Delimiter: aws.String("/")})
	if err == nil {
		step("ListObjects v1(delimiter)", nil, fmt.Sprintf("contents=%d commonPrefixes=%d", len(lod.Contents), len(lod.CommonPrefixes)))
	} else {
		step("ListObjects v1(delimiter)", err, "")
	}

	// Delete versioned object → delete-marker, ListObjectVersions reflects it
	vKey := "edge/versioned.bin"
	_, _ = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &vKey, Body: bytes.NewReader([]byte("v1"))})
	_, _ = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &vKey, Body: bytes.NewReader([]byte("v2"))})
	_, _ = cli.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucket, Key: &vKey})
	lv, err := cli.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: &bucket, Prefix: &vKey})
	if err == nil {
		if len(lv.Versions) == 2 && len(lv.DeleteMarkers) == 1 && aws.ToBool(lv.DeleteMarkers[0].IsLatest) {
			step("Delete-marker after Delete", nil, fmt.Sprintf("v=%d dm=%d", len(lv.Versions), len(lv.DeleteMarkers)))
		} else {
			step("Delete-marker after Delete", fmt.Errorf("v=%d dm=%d latest=%v", len(lv.Versions), len(lv.DeleteMarkers), len(lv.DeleteMarkers) > 0 && aws.ToBool(lv.DeleteMarkers[0].IsLatest)), "")
		}
	} else {
		step("Delete-marker after Delete", err, "")
	}

	// GetObject on deleted versioned object → 404 + x-amz-delete-marker
	_, err = cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &vKey})
	if err != nil {
		step("Get(deleted versioned)", nil, "404 as expected")
	} else {
		step("Get(deleted versioned)", fmt.Errorf("accepted"), "")
	}

	// Restore previous version via versionId
	var prevVID string
	for _, v := range lv.Versions {
		if !aws.ToBool(v.IsLatest) {
			prevVID = aws.ToString(v.VersionId)
			break
		}
	}
	if prevVID == "" && len(lv.Versions) > 0 {
		prevVID = aws.ToString(lv.Versions[0].VersionId)
	}
	if prevVID != "" {
		gv, gerr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &vKey, VersionId: &prevVID})
		if gerr == nil {
			b, _ := io.ReadAll(gv.Body)
			_ = gv.Body.Close()
			step("Get(versionId)", nil, fmt.Sprintf("body=%q", b))
		} else {
			step("Get(versionId)", gerr, "")
		}
	}

	// Conditional GET If-Modified-Since past → 200
	ifKey := "edge/cond.bin"
	_, _ = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &ifKey, Body: bytes.NewReader([]byte("body"))})
	past := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &ifKey, IfModifiedSince: &past})
	step("If-Modified-Since past → 200", err, "")
	future := time.Now().Add(24 * time.Hour)
	_, err = cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &ifKey, IfModifiedSince: &future})
	if err != nil {
		step("If-Modified-Since future → 304", nil, "304 as expected")
	} else {
		step("If-Modified-Since future → 304", fmt.Errorf("accepted"), "")
	}

	// Concurrent writes — 8 PUTs same key, last write wins
	concKey := "edge/concurrent.bin"
	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		i := i
		go func() {
			payload := []byte(fmt.Sprintf("writer-%d", i))
			_, e := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &concKey, Body: bytes.NewReader(payload)})
			done <- e
		}()
	}
	concFails := 0
	for i := 0; i < 8; i++ {
		if e := <-done; e != nil {
			concFails++
		}
	}
	if concFails == 0 {
		step("Concurrent PUTs x8", nil, "all succeeded")
	} else {
		step("Concurrent PUTs x8", fmt.Errorf("%d errors", concFails), "")
	}
	hr, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &concKey})
	if err == nil {
		step("HeadObject(after concurrent)", nil, fmt.Sprintf("size=%d", aws.ToInt64(hr.ContentLength)))
	} else {
		step("HeadObject(after concurrent)", err, "")
	}

	// Empty body PUT/GET
	emptyKey := "edge/empty.bin"
	_, err = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &emptyKey, Body: bytes.NewReader(nil)})
	step("PutObject(empty)", err, "")
	hg, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &emptyKey})
	if err == nil && aws.ToInt64(hg.ContentLength) == 0 {
		step("HeadObject(empty)", nil, "size=0")
	} else {
		step("HeadObject(empty)", fmt.Errorf("size mismatch err=%v size=%d", err, aws.ToInt64(hg.ContentLength)), "")
	}

	// Missing key → 404
	_, err = cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: aws.String("edge/does-not-exist")})
	if err != nil {
		step("HeadObject(missing)", nil, "404 as expected")
	} else {
		step("HeadObject(missing)", fmt.Errorf("accepted"), "")
	}

	// Special chars in key: space, unicode, deep slashes
	specialKeys := []string{
		"edge/with space.txt",
		"edge/déjà-vu/café.txt",
		"edge/a/b/c/d/e/f/g/leaf.bin",
		"edge/percent%20encoded.txt",
	}
	for _, sk := range specialKeys {
		_, e := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: aws.String(sk), Body: bytes.NewReader([]byte("v"))})
		if e != nil {
			step("PutObject("+sk+")", e, "")
			continue
		}
		g, e := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: aws.String(sk)})
		if e != nil {
			step("GetObject("+sk+")", e, "")
			continue
		}
		b, _ := io.ReadAll(g.Body)
		_ = g.Body.Close()
		if string(b) != "v" {
			step("GetObject("+sk+")", fmt.Errorf("body mismatch"), "")
		} else {
			step("Round-trip("+sk+")", nil, "")
		}
	}

	// Pagination: 1200 keys, V2 with max-keys=100
	for i := 0; i < 1200; i++ {
		_, _ = cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: aws.String(fmt.Sprintf("page/k-%04d", i)), Body: bytes.NewReader([]byte("x"))})
	}
	var token *string
	total := 0
	pages := 0
	for {
		lo, perr := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: &bucket, Prefix: aws.String("page/"),
			MaxKeys: aws.Int32(100), ContinuationToken: token,
		})
		if perr != nil {
			step("ListObjectsV2(paginate)", perr, "")
			break
		}
		total += len(lo.Contents)
		pages++
		if !aws.ToBool(lo.IsTruncated) {
			break
		}
		token = lo.NextContinuationToken
		if pages > 50 {
			step("ListObjectsV2(paginate)", fmt.Errorf("too many pages"), "")
			break
		}
	}
	if total == 1200 {
		step("ListObjectsV2(paginate 1200)", nil, fmt.Sprintf("pages=%d total=%d", pages, total))
	} else {
		step("ListObjectsV2(paginate 1200)", fmt.Errorf("got %d total in %d pages", total, pages), "")
	}

	// DeleteObjects batch with mix of present + missing
	dl, err := cli.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: &bucket,
		Delete: &types.Delete{
			Objects: []types.ObjectIdentifier{
				{Key: aws.String("page/k-0000")},
				{Key: aws.String("page/k-0001")},
				{Key: aws.String("page/missing")},
			},
			Quiet: aws.Bool(false),
		},
	})
	if err == nil {
		step("DeleteObjects(mixed)", nil, fmt.Sprintf("deleted=%d errors=%d", len(dl.Deleted), len(dl.Errors)))
	} else {
		step("DeleteObjects(mixed)", err, "")
	}

	// Big multipart 50MiB
	bigKey := "edge/big.bin"
	bigBody := make([]byte, 50*1024*1024)
	_, _ = rand.Read(bigBody)
	uploader := manager.NewUploader(cli, func(u *manager.Uploader) {
		u.PartSize = 8 * 1024 * 1024
		u.Concurrency = 4
	})
	_, err = uploader.Upload(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &bigKey, Body: bytes.NewReader(bigBody)})
	step("Multipart 50MiB", err, "")
	if err == nil {
		gg, gerr := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &bigKey})
		if gerr == nil {
			b, _ := io.ReadAll(gg.Body)
			_ = gg.Body.Close()
			h1 := sha256.Sum256(bigBody)
			h2 := sha256.Sum256(b)
			step("Get(50MiB) sha256", nil, fmt.Sprintf("len=%d ok=%v", len(b), h1 == h2))
		} else {
			step("Get(50MiB)", gerr, "")
		}
	}
}

func runKeyEncodingTests(ctx context.Context, cli *s3.Client, bucket string, step func(string, error, string)) {
	keys := []string{
		"enc/paren(1).txt",
		"enc/with space.txt",
		"enc/plus+sign.txt",
		"enc/ünïcødé-日本.txt",
		"enc//double//slash.txt",
	}

	for _, key := range keys {
		body := []byte("encoded key payload " + key)
		copyKey := key + ".copy"

		if _, err := cli.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: aws.String(key), Body: bytes.NewReader(body)}); err != nil {
			step("KeyEncoding Put "+key, err, "")
			continue
		}

		got, err := readObject(ctx, cli, bucket, key, "")
		if err == nil && got != string(body) {
			err = fmt.Errorf("body mismatch: %q", got)
		}
		step("KeyEncoding Get "+key, err, "")

		lo, err := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: aws.String(key)})
		if err == nil && (len(lo.Contents) != 1 || aws.ToString(lo.Contents[0].Key) != key) {
			err = fmt.Errorf("list prefix returned %d entries", len(lo.Contents))
		}
		step("KeyEncoding List "+key, err, "")

		_, err = cli.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket:     &bucket,
			Key:        aws.String(copyKey),
			CopySource: aws.String(bucket + "/" + copySourceEscape(key)),
		})
		if err == nil {
			got, err = readObject(ctx, cli, bucket, copyKey, "")
			if err == nil && got != string(body) {
				err = fmt.Errorf("copy body mismatch: %q", got)
			}
		}
		step("KeyEncoding Copy "+key, err, "")

		del, err := cli.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: &bucket,
			Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String(key)}, {Key: aws.String(copyKey)}}},
		})
		if err == nil && len(del.Errors) > 0 {
			err = fmt.Errorf("delete errors: %s", aws.ToString(del.Errors[0].Message))
		}
		if err == nil {
			if _, herr := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: aws.String(key)}); herr == nil {
				err = fmt.Errorf("object still present after DeleteObjects")
			}
		}
		step("KeyEncoding DeleteObjects "+key, err, "")
	}
}

func copySourceEscape(key string) string {
	segments := strings.Split(key, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return strings.Join(segments, "/")
}

func runMultipartLimitTests(ctx context.Context, cli *s3.Client, bucket string, step func(string, error, string)) {
	key := "interop/mp-limits.bin"

	cmu, err := cli.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &bucket, Key: &key})
	if err != nil {
		step("MultipartLimits(init)", err, "")
		return
	}
	defer func() {
		_, _ = cli.AbortMultipartUpload(context.Background(), &s3.AbortMultipartUploadInput{Bucket: &bucket, Key: &key, UploadId: cmu.UploadId})
	}()

	var parts []types.CompletedPart
	for n := int32(1); n <= 3; n++ {
		up, err := cli.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:     &bucket,
			Key:        &key,
			UploadId:   cmu.UploadId,
			PartNumber: aws.Int32(n),
			Body:       bytes.NewReader(bytes.Repeat([]byte{byte('a' + n)}, 1024)),
		})
		if err != nil {
			step(fmt.Sprintf("MultipartLimits(part %d)", n), err, "")
			return
		}
		parts = append(parts, types.CompletedPart{PartNumber: aws.Int32(n), ETag: up.ETag})
	}

	first, err := cli.ListParts(ctx, &s3.ListPartsInput{Bucket: &bucket, Key: &key, UploadId: cmu.UploadId, MaxParts: aws.Int32(2)})
	if err == nil && (len(first.Parts) != 2 || !aws.ToBool(first.IsTruncated) || aws.ToString(first.NextPartNumberMarker) != "2") {
		err = fmt.Errorf("page1 parts=%d truncated=%v next=%s", len(first.Parts), aws.ToBool(first.IsTruncated), aws.ToString(first.NextPartNumberMarker))
	}
	step("ListParts(max-parts=2)", err, "")

	second, err := cli.ListParts(ctx, &s3.ListPartsInput{Bucket: &bucket, Key: &key, UploadId: cmu.UploadId, MaxParts: aws.Int32(2), PartNumberMarker: aws.String("2")})
	if err == nil && (len(second.Parts) != 1 || aws.ToInt32(second.Parts[0].PartNumber) != 3 || aws.ToBool(second.IsTruncated)) {
		err = fmt.Errorf("page2 parts=%d truncated=%v", len(second.Parts), aws.ToBool(second.IsTruncated))
	}
	step("ListParts(part-number-marker=2)", err, "")

	_, err = cli.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          &bucket,
		Key:             &key,
		UploadId:        cmu.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	switch {
	case err == nil:
		step("CompleteMultipart(EntityTooSmall)", fmt.Errorf("undersized parts accepted"), "")
	case !strings.Contains(err.Error(), "EntityTooSmall"):
		step("CompleteMultipart(EntityTooSmall)", fmt.Errorf("unexpected error: %v", err), "")
	default:
		step("CompleteMultipart(EntityTooSmall)", nil, "EntityTooSmall as expected")
	}
}

func rawHeadRaw(ctx context.Context, endpoint, bucket, key, ak, sk string) {
	url := endpoint + "/" + bucket + "/" + key
	req, _ := http.NewRequestWithContext(ctx, "HEAD", url, nil)
	emptyHash := sha256.Sum256(nil)
	req.Header.Set("x-amz-content-sha256", hex.EncodeToString(emptyHash[:]))
	signer := v4.NewSigner()
	if err := signer.SignHTTP(ctx, aws.Credentials{AccessKeyID: ak, SecretAccessKey: sk}, req, hex.EncodeToString(emptyHash[:]), "s3", "us-east-1", time.Now()); err != nil {
		fmt.Println("sign err:", err)
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println("raw HEAD err:", err)
		return
	}
	defer resp.Body.Close()
	fmt.Printf("       raw HEAD status=%d\n", resp.StatusCode)
	for k, v := range resp.Header {
		fmt.Printf("       raw HEAD hdr %s: %v\n", k, v)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
