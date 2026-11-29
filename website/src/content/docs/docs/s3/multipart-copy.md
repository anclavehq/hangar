---
title: Server-side multipart copy
description: Fill multipart upload parts from existing objects or byte ranges without sending the data again.
---

`UploadPartCopy` fills a part of a multipart upload with data read from an existing object, or from a byte range of it, on the server. The client sends no object data. Use it to copy objects larger than you want to send in one request, to concatenate several objects, or to cut a large object into pieces.

## Copy an object in parts

Start a multipart upload, copy ranges of the source into parts, then complete the upload:

```bash
EP=http://127.0.0.1:9000

UPLOAD_ID=$(aws --endpoint-url $EP s3api create-multipart-upload \
  --bucket archive --key big.tar --query UploadId --output text)

aws --endpoint-url $EP s3api upload-part-copy \
  --bucket archive --key big.tar --upload-id "$UPLOAD_ID" --part-number 1 \
  --copy-source photos/big.tar --copy-source-range bytes=0-104857599

aws --endpoint-url $EP s3api upload-part-copy \
  --bucket archive --key big.tar --upload-id "$UPLOAD_ID" --part-number 2 \
  --copy-source photos/big.tar --copy-source-range bytes=104857600-209715199

aws --endpoint-url $EP s3api complete-multipart-upload \
  --bucket archive --key big.tar --upload-id "$UPLOAD_ID" \
  --multipart-upload '{"Parts":[{"PartNumber":1,"ETag":"<etag-1>"},{"PartNumber":2,"ETag":"<etag-2>"}]}'
```

Each `upload-part-copy` returns the part's ETag in `CopyPartResult`; pass those ETags to `complete-multipart-upload`. Every part except the last must be at least 5 MiB, as for regular multipart uploads.

## Request

```
PUT /:bucket/:key?partNumber=<N>&uploadId=<id>
x-amz-copy-source: /<src-bucket>/<src-key>[?versionId=<id>]
x-amz-copy-source-range: bytes=<start>-<end>
```

- `partNumber` is between 1 and 10000.
- `x-amz-copy-source` can start with or without `/`. The key is URL-decoded. Add `?versionId=` to copy from a specific version.
- `x-amz-copy-source-range` is optional. Both offsets are inclusive and required, with `0 <= start <= end < source size`. Without it, the whole source is copied.
- The request has no body.

The S3 key needs `read` on the source bucket and `write` on the destination bucket.

## Response

```xml
<CopyPartResult>
  <ETag>"<part-etag>"</ETag>
  <LastModified>2026-11-29T12:00:00.000Z</LastModified>
</CopyPartResult>
```

When the source is versioned, `x-amz-copy-source-version-id` carries the version that was read.

Errors:

- `404 NoSuchKey`: the source does not exist.
- `404 NoSuchUpload`: the upload ID is unknown.
- `400 InvalidArgument`: bad `partNumber`, `x-amz-copy-source` or `x-amz-copy-source-range` syntax, or a range that falls outside the source.
- `412 PreconditionFailed`: a source precondition failed.

## Encryption

The destination upload's encryption settings apply. If the upload was created with SSE-S3 or SSE-C, the copied bytes are encrypted with the destination's key. For an SSE-C upload, send the same `x-amz-server-side-encryption-customer-*` headers as on `CreateMultipartUpload`.

If the source is encrypted with SSE-C, send its key in the `x-amz-copy-source-server-side-encryption-customer-*` headers. See [Encryption](/docs/s3/encryption/).

## Conditional copy

The source preconditions of `CopyObject` also apply here:

| Header | Condition |
|---|---|
| `x-amz-copy-source-if-match` | Source ETag matches |
| `x-amz-copy-source-if-none-match` | Source ETag does not match |
| `x-amz-copy-source-if-modified-since` | Source changed after the date |
| `x-amz-copy-source-if-unmodified-since` | Source did not change after the date |

See [Conditional requests](/docs/s3/conditional-requests/) for the matching rules.

## Limits

- Open-ended ranges such as `bytes=100-` and suffix ranges such as `bytes=-100` are rejected with `400 InvalidArgument`.

Next: address buckets by host name with [Virtual-host addressing](/docs/s3/virtual-host/).
