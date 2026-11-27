---
title: Conditional requests
description: ETag and Last-Modified preconditions for GET, HEAD, PUT, CompleteMultipartUpload, CopyObject, and UploadPartCopy.
---

Hangar honors the standard S3 conditional headers for safe concurrent reads, optimistic-concurrency writes, and conditional copies.

## GET / HEAD

| Header                  | Behavior                                         |
|-------------------------|--------------------------------------------------|
| `If-Match: <etag>`      | 412 PreconditionFailed if ETag mismatch          |
| `If-None-Match: <etag>` | 304 Not Modified if ETag matches                 |
| `If-Modified-Since: <date>`   | 304 if not modified since                  |
| `If-Unmodified-Since: <date>` | 412 if modified since                      |

`<etag>` accepts quoted, unquoted, `W/` weak prefix, and `*` (matches any). Multiple values may be comma-separated.

Dates parse RFC1123 / `http.TimeFormat`. Comparison is at second precision.

## PUT, CompleteMultipartUpload and CopyObject destination

| Header                  | Behavior                                         |
|-------------------------|--------------------------------------------------|
| `If-Match: <etag>`      | 412 if object missing OR ETag mismatch (atomic CAS) |
| `If-None-Match: *`      | 412 if object already exists (create-only)       |

The check and the metadata commit happen under a per-key lock, so two concurrent `If-None-Match: *` writes to the same key cannot both succeed: one gets `200`, the other `412`. This makes the key usable as a lock file (for example the Terraform S3 backend lockfile).

The lock is held inside one Hangar process. In cluster mode, send conditional writes for a given key to the same node.

On `CompleteMultipartUpload` the headers are evaluated when the upload completes; a `412` leaves the upload in place so it can be retried or aborted. On `CopyObject` they apply to the destination key and are checked before any data is copied.

Use cases:

- **CAS update**: `PUT … If-Match: "<oldETag>"` to safely update only if no concurrent writer beat you.
- **Create-only**: `PUT … If-None-Match: *` to avoid overwriting an existing key (e.g. idempotent uploads, write-once semantics).

## CopyObject / UploadPartCopy

Preconditions applied to the **source** object. Mismatch yields `412 PreconditionFailed` and no copy happens. Dates are compared at second precision, like `Last-Modified`, so passing the source's own `Last-Modified` to `-if-unmodified-since` succeeds.

When `-if-match` is present, `-if-unmodified-since` is ignored; when `-if-none-match` is present, `-if-modified-since` is ignored (S3 rules).

| Header                                       | Behavior                              |
|----------------------------------------------|---------------------------------------|
| `x-amz-copy-source-if-match`                 | Source ETag must match                |
| `x-amz-copy-source-if-none-match`            | Source ETag must NOT match            |
| `x-amz-copy-source-if-modified-since`        | Source must have been modified since  |
| `x-amz-copy-source-if-unmodified-since`      | Source must NOT have been modified since |

## Example: safe overwrite

```bash
ETAG=$(curl -sI ... | grep -i ETag | awk '{print $2}' | tr -d '\r')
curl -X PUT ... -H "If-Match: $ETAG" -d 'new content'
# 200 → write succeeded
# 412 → someone else wrote first; refetch & retry
```
