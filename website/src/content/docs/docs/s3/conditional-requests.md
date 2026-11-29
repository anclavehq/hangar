---
title: Conditional requests
description: Use ETag and date preconditions for cache-friendly reads, safe overwrites, create-only writes, conditional deletes and conditional copies.
---

Conditional headers let a client say "only do this if the object is still what I think it is". With them you can skip downloads of unchanged objects, update or delete an object only if nobody else changed it, create a key only if it does not exist yet, and copy only from the source version you expect.

## ETag and date formats

- ETag values can be quoted or unquoted, with or without a `W/` prefix. `*` matches any existing object. Several values can be separated by commas.
- Dates use the HTTP date format, for example `Wed, 21 Oct 2026 07:28:00 GMT`. Comparisons are made at one-second precision, like `Last-Modified`.

## GET and HEAD

| Header | Result when the condition fails |
|---|---|
| `If-Match` | `412 PreconditionFailed` if the ETag does not match |
| `If-Unmodified-Since` | `412 PreconditionFailed` if the object changed after the date |
| `If-None-Match` | `304 Not Modified` if the ETag matches |
| `If-Modified-Since` | `304 Not Modified` if the object did not change after the date |

When `If-Match` is present, `If-Unmodified-Since` is ignored. When `If-None-Match` is present, `If-Modified-Since` is ignored. A `304` response carries `ETag` and `Last-Modified`.

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-object --bucket photos --key report.csv \
  --if-none-match '"<etag-you-already-have>"' report.csv
```

## PutObject, CompleteMultipartUpload and CopyObject destination

| Header | Result |
|---|---|
| `If-Match: <etag>` | `412` if the key does not exist or its ETag does not match |
| `If-None-Match: *` | `412` if the key already exists |
| `If-None-Match: <etag>` | `412` if the key exists with that ETag |

A key whose latest version is a delete marker counts as missing.

The check and the write happen together under a lock on the key, so two concurrent `If-None-Match: *` writes to the same key cannot both succeed: one gets `200`, the other `412`. This makes a key usable as a lock file, for example the Terraform S3 backend lock file.

On `CompleteMultipartUpload`, the headers are checked when the upload completes. A `412` leaves the upload in place, so you can retry or abort it. On `CopyObject`, they apply to the destination key and are checked before any data is copied, then again when the copy is written.

Update an object only if nobody changed it since you read it:

```bash
ETAG=$(aws --endpoint-url http://127.0.0.1:9000 \
  s3api head-object --bucket photos --key config.json \
  --query ETag --output text)

aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object --bucket photos --key config.json --body config.json \
  --if-match "$ETAG"
```

Create a key only if it does not exist:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object --bucket photos --key locks/job-42 --body lock.txt \
  --if-none-match '*'
```

A `412 PreconditionFailed` means another writer got there first: read the object again and retry.

## DeleteObject and DeleteObjects

`DeleteObject` accepts `If-Match` with an ETag or `*`. The condition is checked against the current version of the key, even when the request targets a version with `versionId`.

| Situation | Result |
|---|---|
| ETag matches, or `*` and the key exists | `204`, the delete goes ahead |
| ETag does not match | `412 PreconditionFailed`, nothing is deleted |
| Latest version is a delete marker | `412 PreconditionFailed` |
| Key does not exist | `404 NoSuchKey` |

The check and the delete happen together under the same key lock as conditional writes, so a write that lands between your read and your delete makes the delete fail instead of removing the new object.

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api delete-object --bucket photos --key config.json \
  --if-match "$ETAG"
```

`DeleteObjects` takes the same condition per key, in the `ETag` element of each `Object`. A failed condition shows up as an `<Error>` entry for that key, with code `PreconditionFailed` or `NoSuchKey`; the other keys are still deleted.

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api delete-objects --bucket photos \
  --delete '{"Objects":[{"Key":"config.json","ETag":"'"$ETAG"'"},{"Key":"old.json","ETag":"*"}]}'
```

`x-amz-if-match-last-modified-time` and `x-amz-if-match-size` are ignored, as on AWS S3 general purpose buckets.

## CopyObject and UploadPartCopy source

These headers apply to the source object. If one fails, the request returns `412 PreconditionFailed` and nothing is copied.

| Header | Condition |
|---|---|
| `x-amz-copy-source-if-match` | Source ETag matches |
| `x-amz-copy-source-if-none-match` | Source ETag does not match |
| `x-amz-copy-source-if-modified-since` | Source changed after the date |
| `x-amz-copy-source-if-unmodified-since` | Source did not change after the date |

When `-if-match` is present, `-if-unmodified-since` is ignored. When `-if-none-match` is present, `-if-modified-since` is ignored. Passing the source's own `Last-Modified` to `-if-unmodified-since` succeeds.

## Limits

- The lock that makes conditional writes atomic is held inside one Hangar process. In [cluster mode](/docs/cluster/overview/), two nodes accepting writes for the same key do not share it: send conditional writes for a given key to the same node.

Next: let browsers upload directly with [POST policy uploads](/docs/s3/post-policy/).
