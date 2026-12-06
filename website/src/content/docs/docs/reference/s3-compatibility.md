---
title: S3 compatibility
description: Status of every S3 operation, subresource and header on the Hangar S3 API.
---

This page answers "does Hangar support this S3 feature?". Each row has one status: Supported, Partial or Not supported. Partial means the operation answers like AWS S3 but only part of the feature exists; the note says which part. For setup and client configuration, see [S3 API](/docs/reference/s3-api/).

## Addressing and authentication

| Feature | Status | Notes |
|---------|--------|-------|
| Path-style (`http://host:9000/bucket/key`) | Supported | Default |
| Virtual-host style (`http://bucket.host:9000/key`) | Supported | Set `[s3] virtual_host_base`. Everything before the base is the bucket name, so `a.b.host` addresses bucket `a.b`. Requests to the bare base host stay path-style. See [Virtual-host addressing](/docs/s3/virtual-host/) |
| SigV4 in the `Authorization` header | Supported | `host` and every `x-amz-*` header must be signed |
| SigV4 presigned URLs | Supported | Any operation. `X-Amz-Expires` up to 604800 seconds |
| `aws-chunked` streaming payloads | Supported | Signed and unsigned, with trailing checksums |
| POST policy browser uploads | Supported | Conditions: exact match, `eq` and `starts-with` on any form field, `content-length-range`. SSE-S3, SSE-KMS, SSE-C, `tagging`, Object Lock and `success_action_redirect` fields. See [POST policy](/docs/s3/post-policy/) |
| Anonymous access | Partial | `GET` and `HEAD` on public buckets only |
| SigV2 | Not supported | |
| IAM users, groups and identity policies | Supported | Named users with access keys, groups and AWS-style policies, evaluated for the S3 actions Hangar implements. A policy cannot grant bucket policy changes, Governance bypass or replica writes. See [Users, groups and policies](/docs/operate/iam/) |
| Access keys with permissions | Supported | `read`, `write`, `delete`, `admin` and `replication` permissions and an optional bucket list, for keys not tied to a user |
| STS `AssumeRole` | Supported | Needs `[sts] enabled = true`. Called with the access key of an IAM user that the role trusts, signed for the `sts` service. Legacy keys and session credentials cannot call it. See [Temporary credentials and OIDC sign-in](/docs/operate/sts/) |
| STS `AssumeRoleWithWebIdentity` | Supported | Needs `[sts] enabled = true`. The token of a configured OpenID Connect provider (RS256, ES256 or EdDSA) is the credential. The role must trust the provider and the claims of the token |
| Temporary credentials (`X-Amz-Security-Token`) | Supported | The session policy of `AssumeRole*` can only narrow the role. A session key needs its token on every request, presigned URLs and POST uploads included. 15 minutes to 12 hours, bounded by the role |
| STS `GetCallerIdentity` | Supported | Needs `[sts] enabled = true`. Any signed caller (access key, IAM user key or session) gets its own `UserId` and `Arn`; `Account` is empty. See [Check who you are](/docs/operate/sts/#check-who-you-are) |
| Other STS actions (`GetSessionToken`, `AssumeRoleWithSAML`, `DecodeAuthorizationMessage`) | Not supported | `400 InvalidAction` |

## Object keys

The key is the percent-decoded request path after the bucket name, byte for byte, as on AWS S3. `a%28b%29` is stored as `a(b)`, `+` stays a literal plus, and `//`, `/./`, `/../` and a trailing `/` are part of the key. A path with an invalid percent escape gets `400 InvalidURI`.

Releases up to v0.15.0 stored objects under the still-escaped path. A single-node server rewrites them to the decoded key on first start. A cluster renames them once every node runs v0.18, from the leader, once the metadata of every node is handed off. When the decoded key already names another object, both are kept and the old one stays addressable by its escaped name.

## Bucket operations

| Operation | Status | Notes |
|-----------|--------|-------|
| `ListBuckets` | Supported | Lists only the buckets the key may access. A user key needs `s3:ListAllMyBuckets` and then sees every bucket |
| `CreateBucket` | Supported | `x-amz-bucket-object-lock-enabled: true` creates the bucket with versioning and Object Lock on. Location constraint and ACL headers are ignored. Creating a bucket that exists returns `200` |
| `DeleteBucket` | Supported | Bucket must be empty, otherwise `409 BucketNotEmpty` |
| `HeadBucket` | Supported | Returns `x-amz-bucket-region` |
| `GetBucketLocation` | Supported | Returns the configured `region`, empty for `us-east-1` |
| `GetBucketVersioning` / `PutBucketVersioning` | Supported | `Enabled` and `Suspended`. Suspending a bucket with Object Lock gets `409 InvalidBucketState`. See [Versioning](/docs/s3/versioning/) |
| `GetBucketTagging` / `PutBucketTagging` / `DeleteBucketTagging` | Supported | Up to 10 tags, key up to 128 characters, value up to 256. See [Tagging](/docs/s3/tagging/) |
| `GetBucketCors` / `PutBucketCors` / `DeleteBucketCors` | Supported | Preflight `OPTIONS` included. One `*` per `AllowedOrigin` matches any text, so `https://*.example.com` also matches `https://a.b.example.com`. `Access-Control-Allow-Credentials: true` is sent when the matching origin is not `*`. Preflight errors use the AWS codes and messages. See [CORS](/docs/s3/cors/) |
| `GetBucketCors` / `PutBucketCors` / `DeleteBucketCors` | Supported | Preflight `OPTIONS` included. One `*` per `AllowedOrigin` matches any text, so `https://*.example.com` also matches `https://a.b.example.com`. `Access-Control-Allow-Credentials` is never sent. See [CORS](/docs/s3/cors/) |
| `GetBucketLifecycleConfiguration` / `PutBucketLifecycleConfiguration` / `DeleteBucketLifecycle` | Supported | Prefix, tag, object size and `And` filters, `Expiration` (`Days`, `Date`, `ExpiredObjectDeleteMarker`), `NoncurrentVersionExpiration` and `AbortIncompleteMultipartUpload`. `Transition` and `NoncurrentVersionTransition` are rejected with `400 InvalidStorageClass`. See [Lifecycle](/docs/s3/lifecycle/) |
| `GetBucketEncryption` / `PutBucketEncryption` / `DeleteBucketEncryption` | Supported | `AES256` or `aws:kms` with `KMSMasterKeyID`; `BucketKeyEnabled` is stored and returned. Applied to every write without its own SSE headers: PutObject, CopyObject, CreateMultipartUpload, POST policy uploads and native API uploads. See [Bucket encryption](/docs/s3/bucket-encryption/) |
| `GetObjectLockConfiguration` / `PutObjectLockConfiguration` | Supported | Requires versioning (`409 InvalidBucketState` otherwise). Cannot be turned off once on. See [Object Lock](/docs/s3/object-lock/) |
| `GetBucketLogging` / `PutBucketLogging` | Supported | An empty `BucketLoggingStatus` turns logging off. See [Bucket logging](/docs/s3/bucket-logging/) |
| `GetBucketWebsite` / `PutBucketWebsite` / `DeleteBucketWebsite` | Supported | `IndexDocument`, `ErrorDocument`, `RedirectAllRequestsTo` and `RoutingRules`. See [Static website](/docs/s3/website/) |
| `GetBucketAcl` / `PutBucketAcl` | Partial | `GET` returns owner `FULL_CONTROL`, plus `READ` for the `AllUsers` group while the bucket is public. `PUT` accepts the `private` and `public-read` canned ACLs or an owner `FULL_CONTROL` document. `public-read` makes the bucket public (anonymous `GET` and `HEAD` of objects, no listing), needs an access key with the `admin` permission and obeys the public access block; `private` makes it private again. Anything else gets `501 NotImplemented` |
| `GetBucketPolicy` / `PutBucketPolicy` / `DeleteBucketPolicy` | Supported | AWS policy language with S3 access keys as principals. See [Bucket policies](/docs/s3/bucket-policies/) |
| `GetBucketPolicyStatus` | Supported | `IsPublic` when a statement grants access to everyone |
| `GetPublicAccessBlock` / `PutPublicAccessBlock` / `DeletePublicAccessBlock` | Supported | Per bucket. See [Bucket policies](/docs/s3/bucket-policies/#public-access-block) |
| `GetBucketNotificationConfiguration` / `PutBucketNotificationConfiguration` | Partial | Webhook targets only, through `QueueConfiguration` with an `arn:hangar:sqs::<target-id>:webhook` ARN. Event and prefix/suffix filters supported. Topic, Lambda and EventBridge destinations get `400 InvalidArgument`. See [Event notifications](/docs/s3/event-notifications/) |
| `GetBucketRequestPayment` / `PutBucketRequestPayment` | Partial | `GET` returns `BucketOwner`, `PUT` is accepted and ignored |
| `GetBucketReplication` / `PutBucketReplication` / `DeleteBucketReplication` | Partial | Rules with `Priority`, `Filter` (`Prefix`, `Tag`, `And`), `DeleteMarkerReplication`, `ExistingObjectReplication`, `SourceSelectionCriteria` `SseKmsEncryptedObjects` and the `DeleteReplication` extension. `Destination` `Bucket` is a Hangar target ARN declared with `hangar replication target add`; `Role`, `StorageClass`, `AccessControlTranslation`, metrics and replication time control are not used. Versioning is required on both buckets. See [Bucket replication](/docs/s3/replication/) |
| `GetBucketOwnershipControls` / `PutBucketOwnershipControls` / `DeleteBucketOwnershipControls` | Supported | Stores one rule with `BucketOwnerEnforced`, `BucketOwnerPreferred` or `ObjectWriter` and returns it. A bucket without a rule answers `OwnershipControlsNotFoundError`. Hangar has a single owner, so the value changes no behaviour: ACLs stay limited to `private` either way |
| Analytics, Inventory and Metrics configurations (`Get`, `Put`, `Delete`, `List`) | Partial | Stored and returned as written, up to 1000 per kind and 4 MiB per kind and bucket. Hangar produces no analytics export, inventory report or request metrics from them, so they have no effect. This keeps tools that set them on every bucket, such as Terraform, working |
| Intelligent-Tiering configurations | Not supported | List requests return an empty list. `PUT` returns `501 NotImplemented` |
| Transfer Acceleration | Not supported | `GET` returns an empty configuration |
| S3 Tables and metadata tables, directory buckets (`session`) | Not supported | `501 NotImplemented` |

## Object operations

| Operation | Status | Notes |
|-----------|--------|-------|
| `PutObject` | Supported | SSE-S3, SSE-KMS, SSE-C, checksums, tags, Object Lock headers, user metadata and content headers. `If-Match` and `If-None-Match` preconditions |
| `GetObject` | Supported | Single `Range`, `partNumber`, conditional headers, `response-*` overrides, `versionId` |
| `HeadObject` | Supported | Same headers as `GetObject`, including `Range` and `partNumber` |
| `DeleteObject` | Supported | Versioning-aware. Deleting the current version by `versionId` makes the newest remaining version current. `If-Match` precondition |
| `DeleteObjects` | Supported | Up to 1000 keys per request, `Quiet` mode, per-key `ETag` precondition |
| `CopyObject` | Supported | Metadata and tagging directives, source and destination preconditions, re-encryption between SSE settings |
| `ListObjectsV2` | Supported | `prefix`, `delimiter`, `start-after`, `continuation-token`, `max-keys` (up to 1000), `encoding-type=url` |
| `ListObjects` (v1) | Supported | `prefix`, `delimiter`, `marker`, `max-keys`. `NextMarker` when truncated |
| `ListObjectVersions` | Supported | `prefix`, `delimiter`, `key-marker`, `version-id-marker`, `max-keys`, `encoding-type=url` |
| `GetObjectTagging` / `PutObjectTagging` / `DeleteObjectTagging` | Supported | Per version with `versionId`. Same limits as bucket tags |
| `GetObjectAttributes` | Supported | `ETag`, `Checksum`, `ObjectParts`, `StorageClass`, `ObjectSize` |
| `GetObjectRetention` / `PutObjectRetention` | Supported | GOVERNANCE can be bypassed with an `admin` key and `x-amz-bypass-governance-retention: true`. COMPLIANCE cannot |
| `GetObjectLegalHold` / `PutObjectLegalHold` | Supported | `ON` and `OFF` |
| `GetObjectAcl` / `PutObjectAcl` | Partial | `GET` returns owner `FULL_CONTROL`. `PUT` accepts only the `private` canned ACL or an owner `FULL_CONTROL` document and changes nothing; anything else, including `public-read`, gets `501 NotImplemented`. Make objects public with the bucket ACL or a bucket policy |
| `RestoreObject` | Not supported | Hangar has a single storage class, `STANDARD` |
| `SelectObjectContent` | Not supported | |
| Storage classes and transitions | Not supported | Every object is `STANDARD` |

## Multipart upload

| Operation | Status | Notes |
|-----------|--------|-------|
| `CreateMultipartUpload` | Supported | SSE, user metadata, content headers, `x-amz-tagging`, Object Lock headers and `x-amz-checksum-algorithm` are applied at completion |
| `UploadPart` | Supported | Part numbers 1 to 10000. SSE-C uploads need the customer key headers on every part |
| `UploadPartCopy` | Supported | `x-amz-copy-source-range` and copy-source preconditions. See [Multipart copy](/docs/s3/multipart-copy/) |
| `CompleteMultipartUpload` | Supported | Every part except the last must be at least 5 MiB (`400 EntityTooSmall`). `If-Match` and `If-None-Match` preconditions. Up to 10000 parts |
| `AbortMultipartUpload` | Supported | Lifecycle `AbortIncompleteMultipartUpload` aborts stale uploads automatically |
| `ListMultipartUploads` | Supported | `prefix`, `delimiter`, `key-marker`, `upload-id-marker`, `max-uploads` (up to 1000), `encoding-type=url` |
| `ListParts` | Supported | `max-parts` (default and maximum 1000), `part-number-marker` |

## Headers

### Server-side encryption

See [Encryption](/docs/s3/encryption/).

| Header | Status | Notes |
|--------|--------|-------|
| `x-amz-server-side-encryption: AES256` | Supported | PutObject, CopyObject, CreateMultipartUpload. Echoed on reads. Uses the KMS default key |
| `x-amz-server-side-encryption-customer-algorithm`, `-customer-key`, `-customer-key-MD5` | Supported | PutObject, GetObject, HeadObject, UploadPart, CopyObject destination |
| `x-amz-copy-source-server-side-encryption-customer-*` | Supported | CopyObject and UploadPartCopy source |
| `x-amz-server-side-encryption: aws:kms`, `x-amz-server-side-encryption-aws-kms-key-id` | Supported | PutObject, CopyObject, CreateMultipartUpload, POST policy. Key id, `alias/<id>` or key ARN. Keys live in the built-in KMS, Vault Transit or MinIO KES; AWS KMS is not a backend. Echoed on reads. See [KMS backends and keys](/docs/operate/kms-keys/) |
| `x-amz-server-side-encryption-context`, `x-amz-server-side-encryption-bucket-key-enabled` | Supported | Stored with the object and echoed back. The context, with `aws:s3:arn`, is bound to the object's data key; the bucket key flag does not change how the object is encrypted |
| `x-amz-server-side-encryption: aws:kms:dsse` | Not supported | Rejected with `400` |

### Checksums

| Header | Status | Notes |
|--------|--------|-------|
| `x-amz-checksum-crc32`, `-crc32c`, `-crc64nvme`, `-sha1`, `-sha256` | Supported | Verified against the body, as a header or a trailer. A mismatch is rejected. Returned on PUT, UploadPart and copies, and on GET and HEAD of the whole object when the request sends `x-amz-checksum-mode: ENABLED`, as on AWS. Ranged reads get no checksum |
| `x-amz-sdk-checksum-algorithm` / `x-amz-checksum-algorithm` | Supported | |
| `x-amz-checksum-type` | Supported | `FULL_OBJECT`, or `COMPOSITE` for multipart objects. Multipart uploads get a composite checksum for CRC32, CRC32C, SHA1 and SHA256, and a full-object checksum for CRC64NVME, when every part sent one |
| `Content-MD5` | Supported | Verified against the body |

Hangar does not compute a checksum when the client sends none.

### Object metadata

| Header | Status | Notes |
|--------|--------|-------|
| `Content-Type` | Supported | Stored and returned |
| `x-amz-meta-*` | Supported | Names are lower-cased. Names and values together are limited to 2 KB, larger requests get `400 MetadataTooLarge` |
| `Content-Disposition`, `Content-Encoding`, `Content-Language`, `Expires` | Supported | Stored and returned on GET and HEAD |
| `Cache-Control` | Supported | Returned as stored on public buckets, which default to `public, max-age=3600`. Private buckets always return `private, no-store` |
| `response-*` query parameters | Supported | Override the stored values |
| `x-amz-tagging` | Supported | URL-encoded `k=v&k2=v2` on PutObject, CopyObject (`REPLACE`), CreateMultipartUpload |
| `x-amz-tagging-count` | Supported | Returned on GET and HEAD when the object has tags |
| `x-amz-storage-class` | Partial | Ignored. Every object is `STANDARD` |
| `x-amz-acl`, `x-amz-grant-*` | Partial | Ignored on PutObject, CopyObject, CreateMultipartUpload and CreateBucket: an object is exactly as readable as its bucket. Applications that upload with `public-read`, as Mastodon does by default, need a [public bucket](/docs/s3/bucket-policies/) or a bucket policy that grants `s3:GetObject` to everyone. Use `PutBucketAcl` with `public-read` to change the bucket itself |
| `x-amz-website-redirect-location` | Supported | Stored on PutObject, CopyObject and CreateMultipartUpload, returned on GET and HEAD. Website requests get a `301` to it |

### Reads and preconditions

See [Conditional requests](/docs/s3/conditional-requests/).

| Header | Status | Notes |
|--------|--------|-------|
| `Range: bytes=...` | Partial | One range per request, `206 Partial Content`. A malformed or multi-range header is ignored and the full object returned. An unsatisfiable range gets `416 InvalidRange` |
| `If-Match`, `If-None-Match`, `If-Modified-Since`, `If-Unmodified-Since` | Supported | GET and HEAD |
| `If-Match`, `If-None-Match` on writes | Supported | PutObject, CopyObject destination, CompleteMultipartUpload. Both take `*` or a list of ETags. A key whose latest version is a delete marker counts as missing. Checked atomically on a single node; in cluster mode, two nodes accepting writes for the same key do not share this check |
| `If-Match` on deletes | Supported | DeleteObject header and DeleteObjects per-key `ETag`. `412 PreconditionFailed` on mismatch or when the latest version is a delete marker, `404 NoSuchKey` when the key does not exist. Checked atomically on a single node, with the same cluster-mode caveat as writes |
| `x-amz-if-match-last-modified-time`, `x-amz-if-match-size` | Not supported | Directory-bucket only on AWS S3; ignored |
| `x-amz-copy-source-if-*` | Supported | CopyObject and UploadPartCopy, `412 PreconditionFailed` on mismatch |

### CopyObject

| Header | Status | Notes |
|--------|--------|-------|
| `x-amz-copy-source` | Supported | With `versionId` |
| `x-amz-metadata-directive` | Supported | `COPY` (default) or `REPLACE`. Other values get `400` |
| `x-amz-tagging-directive` | Supported | `COPY` (default) or `REPLACE` |

### Object Lock

| Header | Status | Notes |
|--------|--------|-------|
| `x-amz-object-lock-mode`, `x-amz-object-lock-retain-until-date` | Supported | PutObject, CopyObject, CreateMultipartUpload. Returned on GET and HEAD |
| `x-amz-object-lock-legal-hold` | Supported | `ON` or `OFF`. Returned on GET and HEAD when `ON` |
| `x-amz-bypass-governance-retention` | Supported | DeleteObject, DeleteObjects, PutObjectRetention. Needs an `admin` key |

## Request limits

- Configuration bodies (CORS, lifecycle, tagging, ACL, DeleteObjects and similar XML documents) are limited to 8 MiB.
- `max-keys`, `max-uploads` and `max-parts` are capped at 1000.
- A request that names two subresources (`?tagging&retention`), or carries an empty `uploadId`, `versionId` or `partNumber`, is refused with `400`. No client sends one, and refusing it keeps the action checked by a policy identical to the action that runs.

## Errors

Errors use the standard S3 XML envelope with `Code`, `Message`, `Resource` and `RequestId`. Codes you will see include `AccessDenied`, `InvalidAccessKeyId`, `SignatureDoesNotMatch`, `RequestTimeTooSkewed`, `AuthorizationHeaderMalformed`, `NoSuchBucket`, `NoSuchKey`, `BucketNotEmpty`, `InvalidArgument`, `InvalidRequest`, `InvalidURI`, `InvalidRange`, `EntityTooSmall`, `MalformedXML`, `MetadataTooLarge`, `PreconditionFailed`, `MethodNotAllowed` and `NotImplemented`.

Next: [CLI](/docs/reference/cli/).
