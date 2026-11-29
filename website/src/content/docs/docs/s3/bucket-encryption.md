---
title: Bucket default encryption
description: Make SSE-S3 or SSE-KMS the default for a bucket so uploads are encrypted even when the client sends no encryption header.
---

This page shows you how to set a bucket default so that every upload to the bucket is encrypted with SSE-S3 or SSE-KMS, including uploads from clients that send no encryption header.

Both defaults need a working KMS: a master key with the built-in backend, set as described in [Encryption](/docs/s3/encryption/#set-the-master-key), or a [Vault or KES backend](/docs/operate/kms-keys/#choose-a-backend).

## Set the default

With the CLI:

```sh
hangar bucket encryption set photos
hangar bucket encryption set --algorithm aws:kms --kms-key-id app-data --bucket-key-enabled photos
```

`--algorithm` takes `AES256` (the default) or `aws:kms`. `--kms-key-id` names the [KMS key](/docs/operate/kms-keys/) used with `aws:kms`; without it, uploads use the KMS default key (`hangar-default` unless `[kms] default_key` says otherwise). `--bucket-key-enabled` stores the S3 Bucket Keys flag. The CLI talks to the admin API, so it needs `HANGAR_ADMIN_TOKEN` and, if the server is not on `http://localhost:8080`, `--server`.

With an S3 client:

```sh
aws --endpoint-url http://localhost:9000 \
    s3api put-bucket-encryption --bucket photos \
    --server-side-encryption-configuration \
    '{"Rules":[{"ApplyServerSideEncryptionByDefault":{"SSEAlgorithm":"aws:kms","KMSMasterKeyID":"app-data"},"BucketKeyEnabled":true}]}'
```

The S3 call is `PUT /<bucket>?encryption` with this body:

```xml
<ServerSideEncryptionConfiguration>
  <Rule>
    <ApplyServerSideEncryptionByDefault>
      <SSEAlgorithm>aws:kms</SSEAlgorithm>
      <KMSMasterKeyID>app-data</KMSMasterKeyID>
    </ApplyServerSideEncryptionByDefault>
    <BucketKeyEnabled>true</BucketKeyEnabled>
  </Rule>
</ServerSideEncryptionConfiguration>
```

`KMSMasterKeyID` accepts a key id, `alias/<id>` or a key ARN, and Hangar stores the bare key id. Hangar does not check that the key exists when you set the default: an upload with a missing key fails with `400 KMS.NotFoundException`.

Setting the default needs the `write` permission on the bucket. Any `SSEAlgorithm` other than `AES256` or `aws:kms`, or a malformed `KMSMasterKeyID`, is rejected with `400 InvalidArgument`.

## Read and remove it

| Action  | CLI                                      | S3 call                        |
|---------|------------------------------------------|--------------------------------|
| Read    | `hangar bucket encryption get photos`    | `GET /photos?encryption`       |
| Remove  | `hangar bucket encryption delete photos` | `DELETE /photos?encryption`    |

`GET` returns `SSEAlgorithm`, `KMSMasterKeyID` and `BucketKeyEnabled` as stored. On a bucket with no default it answers `404 ServerSideEncryptionConfigurationNotFoundError`. Deleting the bucket removes its default too.

## How uploads are encrypted

The default applies to `PutObject`, `CreateMultipartUpload`, `CopyObject`, POST policy uploads and native API uploads:

| Request carries                                   | Result                                                   |
|---------------------------------------------------|----------------------------------------------------------|
| No encryption header                              | Encrypted with the default (SSE-S3 or SSE-KMS)           |
| `x-amz-server-side-encryption: AES256`            | Encrypted with SSE-S3                                    |
| `x-amz-server-side-encryption: aws:kms` and a key | Encrypted with SSE-KMS under the key in the request      |
| `x-amz-server-side-encryption: aws:kms`, no key   | SSE-KMS under the default's key, or `hangar-default`     |
| SSE-C headers                                     | Encrypted with the client's key                          |

Responses to uploads that inherit the default carry the same encryption headers as if the client had asked for it: `x-amz-server-side-encryption: AES256`, or `aws:kms` with the key id and `x-amz-server-side-encryption-bucket-key-enabled: true` when the flag is set.

With the built-in KMS backend and no master key configured, an upload that inherits the default fails with `503 ServerSideEncryptionConfigurationNotFoundError`, the same answer as an explicit request.

## Limits

- Objects already in the bucket stay as they are when you set or remove the default.
- Only the first `Rule` is read.
- `BucketKeyEnabled` is stored and returned, but does not change how objects are encrypted.

Next: manage the keys used by SSE-KMS with [KMS keys](/docs/operate/kms-keys/).
