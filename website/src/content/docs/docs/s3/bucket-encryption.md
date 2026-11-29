---
title: Bucket default encryption
description: Make SSE-S3 the default for a bucket so uploads are encrypted even when the client sends no encryption header.
---

This page shows you how to set a bucket default so that every upload to the bucket is encrypted with SSE-S3, including uploads from clients that send no encryption header.

The default uses SSE-S3, so the server needs a master key. Set it first as described in [Encryption](/docs/s3/encryption/#set-the-master-key).

## Set the default

With the CLI:

```sh
hangar bucket encryption set photos
```

`--algorithm` defaults to `AES256`, the only accepted value. The CLI talks to the admin API, so it needs `HANGAR_ADMIN_TOKEN` and, if the server is not on `http://localhost:8080`, `--server`.

With an S3 client:

```sh
aws --endpoint-url http://localhost:9000 \
    s3api put-bucket-encryption --bucket photos \
    --server-side-encryption-configuration \
    '{"Rules":[{"ApplyServerSideEncryptionByDefault":{"SSEAlgorithm":"AES256"}}]}'
```

The S3 call is `PUT /<bucket>?encryption` with this body:

```xml
<ServerSideEncryptionConfiguration>
  <Rule>
    <ApplyServerSideEncryptionByDefault>
      <SSEAlgorithm>AES256</SSEAlgorithm>
    </ApplyServerSideEncryptionByDefault>
  </Rule>
</ServerSideEncryptionConfiguration>
```

Setting the default needs the `write` permission on the bucket. Any `SSEAlgorithm` other than `AES256`, including `aws:kms`, is rejected with `400 InvalidArgument`.

## Read and remove it

| Action  | CLI                                      | S3 call                        |
|---------|------------------------------------------|--------------------------------|
| Read    | `hangar bucket encryption get photos`    | `GET /photos?encryption`       |
| Remove  | `hangar bucket encryption delete photos` | `DELETE /photos?encryption`    |

`GET` on a bucket with no default answers `404 ServerSideEncryptionConfigurationNotFoundError`. Deleting the bucket removes its default too.

## How uploads are encrypted

The default applies to `PutObject` and `CreateMultipartUpload`:

| Request carries                              | Result                              |
|----------------------------------------------|-------------------------------------|
| No encryption header                         | Encrypted with SSE-S3               |
| `x-amz-server-side-encryption: AES256`       | Encrypted with SSE-S3               |
| SSE-C headers                                | Encrypted with the client's key     |

Responses to uploads that inherit the default carry `x-amz-server-side-encryption: AES256`, as if the client had asked for it.

If no master key is configured, an upload that inherits the default fails with `503 ServerSideEncryptionConfigurationNotFoundError`, the same answer as an explicit SSE-S3 request.

## Limits

- Objects already in the bucket stay as they are when you set or remove the default.
- `CopyObject` does not use the default. A copy is encrypted only when the request carries its own encryption header.
- Only the first `Rule` is read. `KMSMasterKeyID` is stored and returned by `GET` but never used, and `BucketKeyEnabled` is ignored.

Next: change the key used for new SSE-S3 objects with [Encryption key rotation](/docs/operate/key-rotation/).
