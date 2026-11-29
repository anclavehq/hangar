---
title: Encryption (SSE)
description: Encrypt objects at rest with a server-held key (SSE-S3) or a key your client sends on every request (SSE-C).
---

This page shows you how to store objects encrypted at rest, either with a key Hangar holds (SSE-S3) or with a key your client supplies on each request (SSE-C), and which errors to expect.

Both modes encrypt object data with AES-256-GCM, and each object is encrypted under its own key.

## SSE-S3

Hangar holds the key. Clients only ask for encryption; reads need nothing extra.

### Set the master key

Generate a 32-byte key and encode it in base64:

```sh
openssl rand -base64 32
```

Put it in `config.toml`:

```toml
[security]
master_key_b64 = "<base64 of 32 bytes>"
```

Or set the `HANGAR_MASTER_KEY` environment variable, which wins over the file. The server refuses to start if the value is not valid base64 or does not decode to exactly 32 bytes. With no key set, SSE-S3 is disabled and the server logs `SSE-S3 disabled` at startup.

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

## SSE-C

Your client holds the key and sends it on every request that reads or writes the object. Hangar uses the key for the request and then discards it. It keeps only the key's MD5 digest, to check that later requests send the same key.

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
| SSE-S3 write, or read of an SSE-S3 object, with no master key set   | 503    | `ServerSideEncryptionConfigurationNotFoundError`  |
| Algorithm other than `AES256`                                       | 400    | `InvalidArgument`                                 |
| SSE-C key not base64, or not 32 bytes                               | 400    | `InvalidArgument`                                 |
| SSE-C MD5 header does not match the key                             | 400    | `InvalidArgument`                                 |
| SSE-C key differs from the one the object was written with          | 400    | `InvalidArgument`                                 |
| SSE-C key or MD5 header missing                                     | 400    | `InvalidRequest`                                  |
| `GetObject` of an SSE-C object without the SSE-C headers            | 400    | `InvalidRequest`                                  |
| SSE-C headers on an unencrypted or SSE-S3 object                    | 400    | `InvalidRequest`                                  |

`HeadObject` on an SSE-C object answers a bare `400` with no body when the SSE-C headers are missing, invalid or carry a different key.

## Limits

- SSE-KMS is not supported. `aws:kms` and the `x-amz-server-side-encryption-aws-kms-key-id` header are rejected.
- Encrypted objects are not deduplicated: two identical encrypted objects take twice the space.
- A copy that reads or writes an encrypted object decrypts and re-encrypts the whole object, so it costs as much as a new upload.
- Browser POST uploads (POST policy) ignore SSE form fields. They are encrypted only through the [bucket default](/docs/s3/bucket-encryption/).

Next: make SSE-S3 the default for a bucket with [Bucket default encryption](/docs/s3/bucket-encryption/).
