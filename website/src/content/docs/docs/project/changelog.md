---
title: Changelog
description: User-facing changes in each Hangar release, newest first.
---

Each section lists the features and fixes of one release, newest first. Release binaries and images are on [GitHub](https://github.com/sowahq/hangar/releases).

## Unreleased

- Breaking: the native HTTP data plane is removed. `GET /:bucket`, `GET`, `HEAD`, `PUT`, `POST` and `DELETE` on `/:bucket/:key` (uploads, downloads, listings, versions and multipart uploads on port 8080) answer `404`. Move scripts and applications to the S3 API on its own port with an S3 key; `aws s3 cp`, `rclone` or any S3 SDK do the same jobs.
- Breaking: bucket tokens are removed with `hangar tokens` and `/admin/buckets/:bucket/tokens`. Tokens stored by earlier releases are deleted at the first start, which logs how many were removed. Replace each token with an S3 key restricted to its bucket and permissions: `hangar s3keys create -p read -p write -b <bucket>`.
- Breaking: `[api] bind_addr` defaults to `127.0.0.1:8080` instead of `:8080`, so the admin API no longer listens on every interface. To reach it from another host or from outside a container, set `bind_addr = "0.0.0.0:8080"` (or a private address) and keep an admin token; in Docker, publish it as `-p 127.0.0.1:8080:8080`.
- Breaking: the admin token must be at least 32 characters, otherwise the server refuses to start. Generate one with `openssl rand -hex 32` and update `[api] admin_token` or `HANGAR_ADMIN_TOKEN` and your CLI environment.
- Breaking: `allow_unauthenticated_admin = true` is refused at startup unless `[api] bind_addr` is a loopback address. Bind the admin API to `127.0.0.1` or set an admin token.
- Breaking: admin API status codes follow the error: a missing bucket, key or configuration answers `404` (it was `400` on several routes), an existing or non-empty bucket and other state conflicts answer `409` (was `400`), validation failures keep `400` with their message, and internal failures answer `500` with `Internal server error` instead of the raw error as `400`. The body stays `{"error": "..."}`. Scripts that matched `400` for these cases must match the new codes.
- Breaking: `POST /admin/lifecycle/run` starts the pass in the background and answers `202` with its status instead of waiting and returning the statistics; a second start while one runs answers `409`. Read the result with `GET /admin/lifecycle/run` or `hangar bucket lifecycle run status`. The statistics fields are now snake case (`objects_expired` instead of `ObjectsExpired`).
- Breaking: anonymous `GET /status` answers only `{"status":"ok","version":"..."}`. Send the admin token as `Authorization: Bearer` to get the health report; the token is checked in constant time and a token without the `Bearer` scheme is no longer accepted.
- Feature: failed admin authentication is throttled per client IP: after 10 failures within a minute the IP gets `429` with `Retry-After` until the minute ends, independently of `[rate_limit]`.
- Fix: layout changes, node removal and drain, and anti-entropy and deep-scrub runs are recorded in the audit log.
- Fix: release binaries and images report their version; the version stamp set at build time never reached the binary.
- Fix: GET and HEAD return the stored checksum only for whole-object reads with `x-amz-checksum-mode: ENABLED`. Ranged reads no longer carry the full-object checksum, which made AWS CLI and SDK multipart downloads fail checksum validation.
- Breaking: `hangar sse activate` and `PUT /admin/sse/keys/:id/activate` are removed; the KMS default key is the active key. `GET /admin/sse/keys` now returns `{"default_key": {...}, "keys": [...]}`, where `default_key` describes the KMS default key and `keys` lists the legacy keyring entries with `id` and `created_at` only, instead of `{"keys": [...]}` with an active flag per entry. `POST /admin/sse/keys/rotate` also returns `latest_version`.
- Feature: bucket replication to Hangar or any S3-compatible store: remote targets declared with `hangar bucket remote add` whose secret keys are sealed through the KMS backend (no master key needed with Vault or KES; secrets sealed with the master key are re-sealed on first use), AWS replication rules through `PutBucketReplication` (S3 keys with the `admin` permission only) and `hangar bucket replication`, every version and optionally delete markers and version deletions sent in order, `x-amz-replication-status`, version ids kept on Hangar targets, resync of missing versions, `GET /admin/replication/status`, a heal pass that resends versions left `PENDING` or `FAILED` and version deletions not acknowledged, with a per-change backoff up to a day, `[replication] concurrency`, `queue_limit` and `heal_interval`, `hangar_replication_backlog`, `hangar_replication_oldest_pending_seconds` and `hangar_replication_pending_deletes` gauges and `hangar_replication_completed_total`, `_failed_total`, `_skipped_ssec_total` and `_bytes_sent_total` counters.
- Change: a sealed data key that does not open for its object (moved, context altered, record corrupted) answers `500 InternalError` instead of `403 AccessDenied`, and is logged as `object tampered` with the bucket, key, version id and KMS key id.
- Fix: bucket policy conditions on browser POST uploads read the encryption, ACL, storage class, Object Lock and tagging values from the signed form fields instead of headers only.
- Fix: an upload that was in progress when event notifications were turned on for its bucket now produces its event.
- Feature: SSE-S3 and SSE-KMS use envelope encryption with pluggable KMS backends (the built-in KMS, HashiCorp Vault Transit with token or AppRole auth, MinIO KES over mTLS) selected under `[kms]`; data keys are bound to their object and encryption context, keys rotate with `hangar kms rotate` and `hangar sse rotate`, `hangar kms rewrap` re-seals stored data keys, an unreachable KMS answers `503`, existing objects stay readable, and `hangar sse activate` with `PUT /admin/sse/keys/:id/activate` is removed.
- Feature: bucket creation, deletion and configuration changes made through the S3 API are written to the audit log.
- Feature: SSE-KMS (`aws:kms`) with named keys managed by Hangar, including bucket default encryption with `KMSMasterKeyID` and `BucketKeyEnabled`, admin API routes under `/admin/kms/keys` and `hangar kms create|list|enable|disable` commands.
- Feature: bucket event notifications (`PutBucketNotificationConfiguration`, `GetBucketNotificationConfiguration`) delivered to webhooks declared under `[[notify.webhook]]`, in the AWS S3 event format, at least once and in order per bucket, with `GET /admin/notify/status` and `hangar_notify_*` metrics.
- Feature: bucket policies (`PutBucketPolicy`, `GetBucketPolicy`, `DeleteBucketPolicy`, `GetBucketPolicyStatus`) and per-bucket Public Access Block, with admin API routes and `hangar bucket policy` and `hangar bucket public-access-block` commands.
- Fix: CORS matches AWS S3: rejected preflights return S3 XML errors (`400 BadRequest`, `403 AccessForbidden`), `Access-Control-Allow-Credentials: true` is sent for non-wildcard origins, and `Vary` lists the CORS request headers.
- Fix: browser POST uploads honour SSE-S3, SSE-C, `tagging` and Object Lock form fields, support `success_action_redirect`, and reject an `x-amz-date` whose date differs from the credential date.
- Fix: deleting a bucket deletes its tokens and removes it from S3 key bucket lists, so a bucket created later with the same name does not inherit that access; a key left with no bucket works on none.
- Feature: conditional deletes: `DeleteObject` honours `If-Match` and `DeleteObjects` honours a per-key `ETag`, with `412 PreconditionFailed` and `404 NoSuchKey` as on AWS S3.
- Feature: `CreateBucket` honours `x-amz-bucket-object-lock-enabled: true` and creates the bucket with versioning and Object Lock enabled.
- Feature: lifecycle rules filter on tags, object size and `And`, and support `Expiration.Date`, `ExpiredObjectDeleteMarker`, `NoncurrentVersionExpiration` and per-rule `AbortIncompleteMultipartUpload`. A tag-only rule no longer expires every object, every matching rule now applies instead of only the longest prefix, and transitions are rejected with `400 InvalidStorageClass`.
- Change: the native `GET /:bucket` listing is paginated (1000 objects per page) and accepts `prefix`, `max_keys` and `continuation_token`.
- Feature: static website hosting supports `RedirectAllRequestsTo`, routing rules and the `x-amz-website-redirect-location` object header; index and error documents honour `Range`, conditional headers and `Cache-Control`, `HEAD` resolves index documents, and a directory path without its trailing slash redirects to it.
- Fix: bucket access log records carry the object size.
- Fix: turning on erasure coding in a cluster that holds replicated data no longer makes that data unreadable; anti-entropy converts it to shards over time.
- Fix: dropping the previous cluster secret after a rotation no longer stops nodes from starting.
- Fix: `hangar cluster layout apply` sends the admin token, and `cluster anti-entropy run` and `deep-scrub run` no longer time out in the CLI after 30 seconds.
- Fix: `hangar bucket delete --force` deletes a non-empty bucket; it is refused on buckets with Object Lock.
- Fix: suspending versioning on a bucket with Object Lock is refused with `409 InvalidBucketState`.
- Fix: browser POST uploads apply the bucket default encryption.
- Fix: `UploadPartCopy` with a range past the end of the source returns `400 InvalidArgument`, as on AWS S3, instead of `500`.
- Fix: write operations (CreateBucket, PutObject, UploadPart, bucket configuration PUTs) now return an empty body, so current AWS CLI and SDK versions no longer report a spurious 500.
- Feature: `hangar healthcheck` command and an unauthenticated `GET /healthz` probe; the Docker image is now a minimal scratch-based image that uses it.
- Feature: CRC64NVME checksums.
- Feature: object keys are percent-decoded as on AWS S3. Single-node servers migrate keys stored in escaped form on first start; when both forms exist, both objects are kept.
- Feature: per-bucket usage is tracked continuously, so quota checks no longer scan the bucket.
- Feature: storage stalls and background errors are logged.
- Fix: listings hide keys and prefixes whose latest version is a delete marker.
- Fix: the server refuses to start with an invalid configuration or master key.
- Fix: bucket tokens use a faster hash; existing tokens are upgraded on first use.
- Fix: the S3 and HTTP listeners resist slow clients, oversized bodies and handler panics.
- Fix: shutdown drains in-flight requests and background jobs before closing storage.
- Fix: background storage work, disk reservations and ingest waits are bounded, and free disk space is reserved so storage never runs out of space mid-write.

## v0.15.0 (2026-09-03)

- Fix: the admin API is denied when no admin token is set, unless `allow_unauthenticated_admin` is turned on. Generated config files are created with mode `0600`.
- Fix: `/status` hides check details unless the request carries the admin token.
- Fix: S3 secret keys and the SSE keyring are encrypted at rest with a key derived from the master key.
- Fix: SSE-C objects are encrypted with a key derived per object.
- Fix: UploadPart verifies the payload SHA-256 sent by the client.
- Fix: POST policy uploads require an expiration. Responses carry security headers and internal errors are masked.
- Fix: `aws-chunked` payloads and XML configuration bodies are size-bounded.
- Fix: cluster mode requires a CA for mutual TLS, accepts RPC calls only after a verified handshake, rejects replayed handshakes and bounds the chunk size accepted from peers.

## v0.14.0 (2026-07-22)

- Feature: edit the permissions and bucket scope of an S3 key with `hangar s3keys update` or `PATCH /admin/s3keys/:id`.

## v0.13.1-beta (2026-07-22)

- Fix: `Cache-Control` follows bucket visibility: stored value or `public, max-age=3600` on public buckets, `private, no-store` on private buckets.

## v0.13.0-beta (2026-07-22)

- Feature: broader AWS S3 compatibility across listings, versions, conditional requests, multipart uploads and bucket subresources.

## v0.12.1 (2026-07-22)

- Feature: make a bucket public or private with `hangar bucket public` or `PUT /admin/buckets/:bucket/public`.
- Fix: `hangar bucket create --public` creates a public bucket.

## v0.12.0 (2026-07-22)

- Feature: admin token authentication, a `/healthz` endpoint and native TLS.
- Feature: the CLI covers the full admin API.

## v0.11.0-beta (2026-05-17)

- Feature (cluster): deep scrub for erasure-coded data.
- Feature (cluster): shared secret rotation with a primary and a previous secret.
- Feature (cluster): eager rebalance when the layout changes.
- Feature (cluster): zone-aware placement.

## v0.10.0-beta (2026-05-17)

- Feature: cluster mode (beta) with replication and erasure coding, seed-based bootstrap, layouts, draining, anti-entropy repair and optional mutual TLS between nodes.
- Feature: `hangar cluster` commands, including `cluster init` to generate a shared secret and configuration block.
- Feature: cluster metrics.
- Feature: scrub reports skipped erasure-coded shards.
- Fix (cluster): erasure coding is opt-in, draining nodes take no new writes, and anti-entropy rebuilds missing shards.

## v0.9.2 (2026-05-17)

- Feature: static website hosting with anonymous serving on public buckets.
- Feature: bucket access logging.
- Feature: virtual-host addressing with `[s3] virtual_host_base`.
- Feature: bucket and object tagging, `x-amz-tagging` on PutObject and `x-amz-tagging-count` on reads.
- Feature: POST policy browser uploads.
- Feature: ListObjects v1, ListObjectVersions, GetObjectAttributes, GetBucketLocation and the bucket versioning XML API.
- Feature: UploadPartCopy, and copy-source conditional headers on CopyObject and UploadPartCopy.
- Feature: conditional headers on GET, HEAD and PUT.
- Feature: ACL, policy, notification and request-payment operations answer as AWS S3 does for an unconfigured bucket.
- Feature: CLI commands for bucket website, logging, tagging, CORS and lifecycle.
- Fix: SigV4 signatures for keys containing a literal `%`.
- Fix: ListObjectsV2 no longer skips a key after a continuation token.
- Fix: POST policy form fields are case-insensitive and support the `${filename}` key template.
- Fix: GetObjectAttributes accepts attributes sent as several headers.

## v0.9.1 (2026-05-16)

- Feature: Object Lock with bucket configuration, retention and legal hold, enforced on delete and overwrite.
- Feature: bucket default encryption.
- Feature: CLI commands for bucket encryption and Object Lock.
- Feature: `[storage] sync_writes` setting for metadata write durability.

## v0.9.0 (2026-05-16)

First release.

- S3 API: SigV4 and presigned URLs, `aws-chunked` payloads, core bucket and object operations, HeadBucket, DeleteObjects, CopyObject and multipart uploads.
- Encryption: SSE-S3 and SSE-C, master key from the config file or the environment, SSE key rotation.
- Checksums: `x-amz-checksum-*` headers stored and returned.
- Per-bucket CORS and lifecycle rules.
- Versioning, quotas, range requests, bucket tokens, S3 access keys and rate limiting.
- Audit log, Prometheus metrics, integrity scrub, disk-space safeguards and offline backup and restore.
- Garbage collection and graceful shutdown.
