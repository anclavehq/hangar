---
title: Encryption (SSE)
description: Encrypt objects at rest with a server-managed key (SSE-S3), a named KMS key held by Hangar, Vault or KES (SSE-KMS), or a key your client sends on every request (SSE-C).
---

This page shows you how to store objects encrypted at rest, with a key the server manages (SSE-S3), with a named key from a KMS (SSE-KMS), or with a key your client supplies on each request (SSE-C), and which errors to expect.

All three modes encrypt object data with AES-256-GCM, and each object is encrypted under its own key.

## How SSE-S3 and SSE-KMS keys work

For every SSE-S3 or SSE-KMS object, Hangar generates a random 256-bit data key and encrypts the object with it. The KMS then encrypts (seals) the data key, and Hangar stores only the sealed copy with the object. Reading the object asks the KMS to open the data key again.

The KMS is one of three [backends](/docs/operate/kms-keys/#choose-a-backend): the built-in local KMS, HashiCorp Vault Transit or MinIO KES. With Vault or KES, the KMS root keys never leave the KMS.

Each sealed data key is bound to its bucket, object key and encryption context. A sealed key copied to another object, or an object whose stored context was changed, fails to open: the request gets `500 InternalError` with a generic message, and the server logs an `object tampered` error naming the bucket, key, version id and KMS key id, never key material. Copies get a fresh data key for the destination.

SSE-S3 uses the KMS default key: `hangar-default`, or the key set in [`[kms] default_key`](/docs/configure/configuration/#kms).

## SSE-S3

The server manages the key. Clients only ask for encryption; reads need nothing extra.

### Set the master key

With the local KMS backend, which is the default, the keys are protected by a master key. On first start the server generates one into `<data_directory>/secrets/master-key`, so SSE-S3 works with no setup. To provide your own, generate a 32-byte key and encode it in base64:

```sh
openssl rand -base64 32
```

Put it in `config.toml`:

```toml
[security]
master_key = "<base64 of 32 bytes>"
```

Or set `HANGAR_MASTER_KEY`, or `HANGAR_MASTER_KEY_FILE` with the path of a file holding it; both win over the file. Keeping the key outside the data directory is what protects it, see [Secrets](/docs/configure/configuration/#secrets). The server refuses to start if the value is not valid base64 or does not decode to exactly 32 bytes. In cluster mode no key is generated: with the local backend and no key set, SSE-S3 and SSE-KMS are disabled and the server logs a warning at startup. With the Vault or KES backend, SSE-S3 and SSE-KMS work without a master key.

Keep the master key unchanged for the life of the data directory and store a copy outside the server. To change the key used for new objects, rotate it through Hangar instead: see [Encryption key rotation](/docs/operate/key-rotation/).

### Write and read

Ask for SSE-S3 on upload:

```sh
aws --endpoint-url http://localhost:9000 \
    s3 cp ./file.bin s3://photos/file.bin \
    --sse AES256
```

The raw header is `x-amz-server-side-encryption: AES256`. Hangar accepts it on `PutObject`, `CreateMultipartUpload` and `CopyObject` (for the destination). Parts of an SSE-S3 multipart upload need no header: they inherit the setting from `CreateMultipartUpload`.

Reads need no header. `GetObject`, `HeadObject`, `PutObject`, `CopyObject` and `CompleteMultipartUpload` responses carry `x-amz-server-side-encryption: AES256` for SSE-S3 objects.

To encrypt every upload to a bucket without changing clients, set a [bucket default](/docs/s3/bucket-encryption/).

## SSE-KMS

Each object is encrypted under the KMS key the request names. You create, list, rotate, enable and disable keys with the [`hangar kms`](/docs/operate/kms-keys/) commands.

### Write and read

Ask for SSE-KMS on upload, with or without a key:

```sh
aws --endpoint-url http://localhost:9000 \
    s3 cp ./file.bin s3://photos/file.bin \
    --sse aws:kms --sse-kms-key-id app-data
```

| Header                                               | Value                                                        |
|------------------------------------------------------|--------------------------------------------------------------|
| `x-amz-server-side-encryption`                       | `aws:kms`                                                    |
| `x-amz-server-side-encryption-aws-kms-key-id`        | Key id, `alias/<id>` or `arn:aws:kms:<region>:<account>:key/<id>` |
| `x-amz-server-side-encryption-context`               | Base64 of a JSON object of string pairs, optional            |
| `x-amz-server-side-encryption-bucket-key-enabled`    | `true` or `false`, optional                                  |

Hangar accepts these headers on `PutObject`, `CreateMultipartUpload`, `CopyObject` (for the destination) and POST policy uploads. Parts of an SSE-KMS multipart upload need no header: they use the key named on `CreateMultipartUpload`.

Without a key id, Hangar uses the bucket default key if the [bucket default](/docs/s3/bucket-encryption/) names one, and otherwise the KMS default key, which it creates on the first request that needs it. A key id that does not exist is an error: only the default key is created for you.

### Encryption context

The encryption context you send is bound to the data key together with `aws:s3:arn`, set to `arn:aws:s3:::<bucket>/<key>`, as on AWS. Hangar stores the context you sent and returns it as given; reads need no context header. The bucket key flag is stored and returned, and has no effect on how the object is encrypted.

Reads need no header. `GetObject`, `HeadObject`, `PutObject`, `CopyObject`, `CreateMultipartUpload`, `UploadPart`, `UploadPartCopy` and `CompleteMultipartUpload` responses carry `x-amz-server-side-encryption: aws:kms`, the key id in `x-amz-server-side-encryption-aws-kms-key-id`, the context if one was sent, and `x-amz-server-side-encryption-bucket-key-enabled: true` when the flag is set.

### Disabled keys

With the local backend, disabling a key blocks every read and write that needs it until you enable it again. `HeadObject` still answers, since it does not decrypt. Keys are never deleted, because the objects encrypted under them would become unreadable.

### When the KMS is unreachable

Hangar never stores an object unencrypted because the KMS did not answer. An SSE-S3 or SSE-KMS write, or a read of such an object, fails with `503 ServiceUnavailable` while the KMS is unreachable, and succeeds again once it answers. SDKs retry `503` on their own.

Recently used data keys are kept in memory for up to 5 minutes, so reads of hot objects do not reach the KMS every time.

## SSE-C

Your client holds the key and sends it on every request that reads or writes the object. Hangar uses the key for the request and then discards it. It keeps only the key's MD5 digest, to check that later requests send the same key. SSE-C does not use the KMS.

### Headers

| Header                                              | Value                               |
|-----------------------------------------------------|-------------------------------------|
| `x-amz-server-side-encryption-customer-algorithm`   | `AES256`                            |
| `x-amz-server-side-encryption-customer-key`         | base64 of a 32-byte key             |
| `x-amz-server-side-encryption-customer-key-md5`     | base64 of the MD5 of the raw key    |

Send all three on `PutObject`, `GetObject`, `HeadObject`, `CreateMultipartUpload` and on every `UploadPart` and `UploadPartCopy` of an SSE-C multipart upload.

```python
s3.put_object(
    Bucket="photos",
    Key="file.bin",
    Body=data,
    SSECustomerAlgorithm="AES256",
    SSECustomerKey=customer_key,
)

s3.get_object(
    Bucket="photos",
    Key="file.bin",
    SSECustomerAlgorithm="AES256",
    SSECustomerKey=customer_key,
)
```

boto3 computes the MD5 header for you. The key travels in request headers, so send SSE-C requests over [TLS](/docs/deploy/tls/).

If you lose the key, the object cannot be read. Hangar has no way to recover it.

### Copy an SSE-C object

`CopyObject` and `UploadPartCopy` take the source key in the `x-amz-copy-source-server-side-encryption-customer-algorithm`, `-key` and `-key-md5` headers. Send the usual SSE-C headers too if the destination should be SSE-C encrypted, or `x-amz-server-side-encryption: AES256` for SSE-S3.

A copy without any destination encryption header uses the [bucket default](/docs/s3/bucket-encryption/) of the destination bucket. Without a default, it is stored unencrypted, even when the source is encrypted.

## Errors

| Situation                                                           | Status | Code                                              |
|---------------------------------------------------------------------|--------|---------------------------------------------------|
| SSE-S3 or SSE-KMS write, or read of such an object, with the local backend and no master key set | 503 | `ServerSideEncryptionConfigurationNotFoundError` |
| SSE-S3 or SSE-KMS write, or read of such an object, while the KMS is unreachable | 503 | `ServiceUnavailable` |
| Sealed data key that does not open for this object (copied from another object, context changed, record corrupted) | 500 | `InternalError` |
| Algorithm other than `AES256` or `aws:kms`                          | 400    | `InvalidArgument`                                 |
| KMS key id that does not exist                                      | 400    | `KMS.NotFoundException`                           |
| SSE-KMS write, or read of an SSE-KMS object, with a disabled key    | 400    | `KMS.DisabledException`                           |
| Malformed KMS key id, encryption context or bucket key value        | 400    | `InvalidArgument`                                 |
| KMS key id or encryption context sent with `AES256`                 | 400    | `InvalidArgument`                                 |
| SSE-C key not base64, or not 32 bytes                               | 400    | `InvalidArgument`                                 |
| SSE-C MD5 header does not match the key                             | 400    | `InvalidArgument`                                 |
| SSE-C key differs from the one the object was written with          | 400    | `InvalidArgument`                                 |
| SSE-C key or MD5 header missing                                     | 400    | `InvalidRequest`                                  |
| `GetObject` of an SSE-C object without the SSE-C headers            | 400    | `InvalidRequest`                                  |
| SSE-C headers on an unencrypted, SSE-S3 or SSE-KMS object           | 400    | `InvalidRequest`                                  |

`HeadObject` on an SSE-C object answers a bare `400` with no body when the SSE-C headers are missing, invalid or carry a different key.

## Limits

- AWS KMS is not a supported backend, and `aws:kms:dsse` is rejected.
- Encrypted objects are not deduplicated: two identical encrypted objects take twice the space.
- A copy that reads or writes an encrypted object decrypts and re-encrypts the whole object, so it costs as much as a new upload.
- A data key opened by the KMS stays usable from memory for up to 5 minutes. A key revoked or disabled in Vault or KES stops reads of hot objects within that time.

Next: make SSE-S3 or SSE-KMS the default for a bucket with [Bucket default encryption](/docs/s3/bucket-encryption/).
