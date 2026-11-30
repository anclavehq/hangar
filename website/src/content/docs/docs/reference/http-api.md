---
title: HTTP API
description: Endpoints of the native HTTP API on port 8080, covering health probes, the admin API and token-authenticated object access.
---

This page lists every route of the native HTTP API, which listens on `[api] bind_addr` (default `:8080`). It serves three things: health probes, the admin API under `/admin`, and a simple object API authenticated with bucket tokens. For S3 clients, use the [S3 API](/docs/reference/s3-api/) on its own port instead.

All JSON errors have the shape `{"error": "<message>"}`. Every response carries `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` and `Referrer-Policy: no-referrer`. JSON responses also carry `Content-Security-Policy: default-src 'none'`.

When `[rate_limit] enabled = true`, every route except `/healthz` is rate limited per client IP (`[rate_limit] max` requests per `window_sec` seconds). Over the limit, Hangar answers `429` with `Rate limit exceeded`.

## Health

| Method | Path       | Auth | Response |
|--------|------------|------|----------|
| `GET`  | `/healthz` | None | Always `200` with `{"status":"ok"}` while the process serves requests |
| `GET`  | `/status`  | None | `200` with a health report |

`/healthz` is the liveness probe used by `hangar healthcheck` and the Docker image.

`/status` always answers `200`. Read the `status` field: `ok`, or `degraded` when the database or the data directory is unavailable. The body also has `db`, `data_dir_ok`, `gc_last_tick` and a `checks` list. When the request carries the admin token (or the admin API runs without a token, see below), the report adds `disk_free_bytes`, `go_version` and the detail of each failed check.

```sh
curl http://localhost:8080/status
```

## Admin authentication

Every `/admin` route requires `Authorization: Bearer <admin token>`. Set the token with `[api] admin_token` or the `HANGAR_ADMIN_TOKEN` environment variable; the environment variable wins when both are set.

| Situation | Result |
|-----------|--------|
| No admin token configured | `503` `Admin API disabled: no admin token configured` |
| No admin token configured and `[api] allow_unauthenticated_admin = true` | Admin API open to anyone who can reach the port |
| Missing or malformed `Authorization` header | `401` |
| Wrong token | `401` `Unauthorized` |

Admin request bodies are limited to 1 MiB; larger bodies get `413` `Request body too large`. Changes to buckets, bucket configuration, tokens, S3 keys, SSE keys, KMS keys and lifecycle runs are recorded in the [audit log](/docs/operate/audit/) when it is enabled.

The examples below read the admin token from the shell:

```sh
export HANGAR_ADMIN_TOKEN=change-me
```

## Admin: buckets

| Method   | Path                               | Body | Purpose |
|----------|------------------------------------|------|---------|
| `GET`    | `/admin/buckets`                   | | List buckets |
| `PUT`    | `/admin/buckets/:bucket`           | Optional `{"public": true}` | Create a bucket, `201` |
| `GET`    | `/admin/buckets/:bucket`           | | Bucket info, `404` if missing |
| `DELETE` | `/admin/buckets/:bucket`           | | Delete a bucket. It must be empty, otherwise `400`. `?force=true` also deletes its objects, versions and pending uploads; it answers `400` on a bucket with Object Lock |
| `PUT`    | `/admin/buckets/:bucket/public`    | `{"public": true}` | Make the bucket public or private |
| `PUT`    | `/admin/buckets/:bucket/quota`     | `{"max_bytes": 0, "max_objects": 0}` | Set quotas. `0` means no limit |
| `PUT`    | `/admin/buckets/:bucket/versioning`| `{"enabled": true}` | Enable (`true`) or suspend (`false`) versioning |

Bucket names follow the AWS S3 naming rules; an invalid name gets `400`.

```sh
curl -X PUT -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/buckets/photos

curl -X PUT -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/buckets/photos/quota \
  -H 'Content-Type: application/json' \
  -d '{"max_bytes": 1073741824, "max_objects": 10000}'
```

## Admin: bucket configuration

These routes set the same configuration as the matching S3 subresources, with JSON bodies. `GET` returns `404` when the configuration is not set. `DELETE` returns `{"deleted": true}`.

| Path | Methods | Body | Feature page |
|------|---------|------|--------------|
| `/admin/buckets/:bucket/encryption`  | `PUT` `GET` `DELETE` | `{"algorithm": "aws:kms", "kms_key_id": "app", "bucket_key_enabled": true}` | [Bucket encryption](/docs/s3/bucket-encryption/) |
| `/admin/buckets/:bucket/object-lock` | `PUT` `GET` | `{"enabled": true, "default_retention": {"mode": "GOVERNANCE", "days": 30}}` | [Object Lock](/docs/s3/object-lock/) |
| `/admin/buckets/:bucket/website`     | `PUT` `GET` `DELETE` | `{"index_document": "index.html", "error_document": "404.html"}` | [Static website](/docs/s3/website/) |
| `/admin/buckets/:bucket/logging`     | `PUT` `GET` `DELETE` | `{"target_bucket": "logs", "target_prefix": "photos/"}` | [Bucket logging](/docs/s3/bucket-logging/) |
| `/admin/buckets/:bucket/tagging`     | `PUT` `GET` `DELETE` | `[{"key": "team", "value": "media"}]` | [Tagging](/docs/s3/tagging/) |
| `/admin/buckets/:bucket/cors`        | `PUT` `GET` `DELETE` | `{"rules": [{"allowed_origins": ["*"], "allowed_methods": ["GET"]}]}` | [CORS](/docs/s3/cors/) |
| `/admin/buckets/:bucket/lifecycle`   | `PUT` `GET` `DELETE` | `{"rules": [{"id": "tmp", "enabled": true, "prefix": "tmp/", "expiration_days": 7}]}` | [Lifecycle](/docs/s3/lifecycle/) |
| `/admin/buckets/:bucket/policy`   | `PUT` `GET` `DELETE` | The policy JSON document itself | [Bucket policies](/docs/s3/bucket-policies/) |
| `/admin/buckets/:bucket/public-access-block`   | `PUT` `GET` `DELETE` | `{"block_public_acls": true, "ignore_public_acls": true, "block_public_policy": true, "restrict_public_buckets": true}` | [Public Access Block](/docs/s3/bucket-policies/#public-access-block) |

Encryption accepts `AES256` or `aws:kms`; `kms_key_id` and `bucket_key_enabled` apply to `aws:kms`. Object Lock needs versioning on the bucket first (`409` otherwise) and has no `DELETE`. `default_retention` also accepts `years` instead of `days`. CORS rules also take `id`, `allowed_headers`, `expose_headers` and `max_age_seconds`. Lifecycle rules also take `tags`, `object_size_greater_than`, `object_size_less_than`, `expiration_date`, `expired_object_delete_marker`, `noncurrent_days`, `newer_noncurrent_versions` and `abort_multipart_after_days`.

## Admin: bucket tokens

Bucket tokens authenticate the native object API below. A token belongs to one bucket.

| Method   | Path                                | Purpose |
|----------|-------------------------------------|---------|
| `POST`   | `/admin/buckets/:bucket/tokens`     | Create a token, `201` |
| `GET`    | `/admin/buckets/:bucket/tokens`     | List tokens (`id`, `bucket`, `permissions`, `created_at`) |
| `DELETE` | `/admin/buckets/:bucket/tokens/:id` | Revoke a token, `204` |

Permissions are `read`, `write`, `delete` and `admin`; `admin` grants the other three.

```sh
curl -X POST -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/buckets/photos/tokens \
  -H 'Content-Type: application/json' \
  -d '{"permissions": ["read", "write"]}'
```

```json
{
  "token": "<id>.<secret>",
  "id": "<id>",
  "permissions": ["read", "write"],
  "bucket": "photos"
}
```

The full `token` value appears only in this response. Store it now: Hangar keeps only a hash.

## Admin: S3 access keys

| Method   | Path                | Purpose |
|----------|---------------------|---------|
| `POST`   | `/admin/s3keys`     | Create a key, `201` |
| `GET`    | `/admin/s3keys`     | List keys, without secrets |
| `PATCH`  | `/admin/s3keys/:id` | Replace the permissions and bucket scope of a key |
| `DELETE` | `/admin/s3keys/:id` | Delete a key, `204` |

The body of `POST` and `PATCH` is `{"permissions": [...], "buckets": [...]}`. `permissions` is required and takes the same values as bucket tokens. `buckets` is optional; an empty list gives access to every bucket. `PATCH` replaces both lists.

```sh
curl -X POST -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/s3keys \
  -H 'Content-Type: application/json' \
  -d '{"permissions": ["read", "write"], "buckets": ["photos"]}'
```

The response holds `access_key_id`, `secret_key`, `permissions`, `buckets` and `created_at`. The `secret_key` appears only in the create response. In the list response, a key whose last bucket was deleted carries `"buckets_revoked": true` and works on no bucket; a `PATCH` clears it.

## Admin: SSE keys

See [Key rotation](/docs/operate/key-rotation/) for the workflow.

| Method | Path                           | Purpose |
|--------|--------------------------------|---------|
| `GET`  | `/admin/sse/keys`              | `{"default_key": {...}, "keys": [...]}`: the KMS default key and the legacy keyring entries (`id`, `created_at`) |
| `POST` | `/admin/sse/keys/rotate`       | Add a version to the KMS default key; returns `active_key_id` and `latest_version` |

Existing objects stay readable under the key version that sealed them; new writes use the latest version.

## Admin: KMS keys

See [KMS keys](/docs/operate/kms-keys/) for the workflow.

| Method | Path                             | Body | Purpose |
|--------|----------------------------------|------|---------|
| `POST` | `/admin/kms/keys`                | `{"id"?, "description"?}` | Create a key; `201` with the key, `409` if the id exists |
| `GET`  | `/admin/kms/keys`                | | List keys (`id`, `description`, `created_at`, `enabled`) |
| `GET`  | `/admin/kms/keys/:id`            | | Show a key with `latest_version` |
| `POST` | `/admin/kms/keys/:id/rotate`     | | Add a key version |
| `POST` | `/admin/kms/keys/:id/enable`     | | Enable a key |
| `POST` | `/admin/kms/keys/:id/disable`    | | Disable a key: reads and writes that need it fail |
| `POST` | `/admin/kms/rewrap`              | `{"bucket"?}` | Start or resume the rewrap job; `202` with its status, `409` if one runs |
| `GET`  | `/admin/kms/rewrap`              | | Rewrap job status: `state`, `scanned`, `rewrapped`, `failed`, `last_error` |

An unknown id answers `404`. URL-encode an id that contains `/`. With the local backend and no master key, creating a key answers `503`, and so does any call while Vault or KES is unreachable. An operation the backend does not offer (enable and disable on Vault and KES, rotate and rewrap on KES) answers `501`.

## Admin: replication

| Method   | Path                                       | Body | Purpose |
|----------|--------------------------------------------|------|---------|
| `POST`   | `/admin/buckets/:bucket/remote-targets`     | `{"endpoint", "target_bucket", "region"?, "access_key_id", "secret_key"}` | Declare a remote target; `201` with the target and its `arn`, plus `warnings` when the target refuses `HEAD` on its bucket |
| `GET`    | `/admin/buckets/:bucket/remote-targets`     | | List the targets of a bucket, without secrets |
| `DELETE` | `/admin/buckets/:bucket/remote-targets/:id` | | Remove a target; `409` while a rule uses it |
| `PUT`    | `/admin/buckets/:bucket/replication`        | `{"rules": [...]}` | Set the replication rules |
| `GET`    | `/admin/buckets/:bucket/replication`        | | Return the rules; `404` when none are set |
| `DELETE` | `/admin/buckets/:bucket/replication`        | | Remove the rules and stop replicating |
| `POST`   | `/admin/buckets/:bucket/replication/resync` | `{"target"?}` | Start a resync to one target ARN or to all; `202` |
| `GET`    | `/admin/replication/status`                 | | Progress per bucket and target; `?bucket=` narrows it |

Declaring a target checks the target bucket: an unreachable bucket or wrong credentials answer `502`, a target without versioning `400`. When the KMS backend cannot seal or open the target secret key (unreachable, or the built-in backend without a master key), declaring a target or setting rules answers `503`. Setting rules on an unversioned bucket answers `400`. See [Bucket replication](/docs/s3/replication/) for the rule fields and the status format.

## Admin: lifecycle, notifications and audit

| Method | Path                   | Purpose |
|--------|------------------------|---------|
| `POST` | `/admin/lifecycle/run` | Run a lifecycle pass on all buckets now and return its statistics |
| `GET`  | `/admin/notify/status` | Delivery state of each webhook target |
| `GET`  | `/admin/audit`         | Return the most recent audit events |

`/admin/notify/status` returns `{"targets": [...]}` with, per target, `id`, `backlog`, `oldest_pending_seconds`, `delivered`, `dropped`, and `last_error` and `last_error_at` once a delivery has failed. The list is empty when no `[[notify.webhook]]` is configured. See [Event notifications](/docs/s3/event-notifications/#watch-delivery).

`/admin/audit` takes `?limit=` (default 100, capped at 1000; a non-positive or non-numeric value gets `400`). It answers `503` `Audit log disabled` when `[audit] enabled = false`. The response is `{"events": [...], "count": N}`.

## Admin: cluster

These routes answer `503` `cluster mode disabled` on a single-node server. See [Cluster mode](/docs/cluster/overview/).

| Method   | Path                              | Purpose |
|----------|-----------------------------------|---------|
| `GET`    | `/admin/cluster/status`           | This node's view of the cluster and its peers |
| `GET`    | `/admin/cluster/layout`           | Current layout, `404` if none was applied |
| `PUT`    | `/admin/cluster/layout`           | Apply a layout (JSON body) |
| `DELETE` | `/admin/cluster/node/:id`         | Remove a node from the layout |
| `POST`   | `/admin/cluster/node/:id/drain`   | Mark a node as draining |
| `POST`   | `/admin/cluster/anti-entropy/run` | Run an anti-entropy repair pass |
| `POST`   | `/admin/cluster/deep-scrub/run`   | Run a deep-scrub pass; requires erasure coding (`400` otherwise) |
| `GET`    | `/admin/cluster/secret/status`    | Fingerprints of the current and previous shared secrets |

## Objects

The native object API addresses objects as `/:bucket/:key` and authenticates with a bucket token: `Authorization: Bearer <id>.<secret>`.

| Method   | Path                                     | Permission | Purpose |
|----------|------------------------------------------|------------|---------|
| `GET`    | `/:bucket`                               | `read`   | List objects, 1000 per page at most. Query: `prefix`, `max_keys` (1 to 1000), `continuation_token`. Returns `{"objects": [...], "count": N, "is_truncated": bool, "next_continuation_token": "..."}`; send the token back to get the next page |
| `PUT`    | `/:bucket/:key`                          | `write`  | Upload an object (raw body) |
| `GET`    | `/:bucket/:key`                          | `read`   | Download an object |
| `HEAD`   | `/:bucket/:key`                          | `read`   | Same headers as `GET`, no body |
| `DELETE` | `/:bucket/:key`                          | `delete` | Delete an object, `204` |
| `GET`    | `/:bucket/:key?versions`                 | `read`   | List the versions of a key |
| `GET`    | `/:bucket/:key?versionId=<id>`           | `read`   | Download a specific version |
| `DELETE` | `/:bucket/:key?versionId=<id>`           | `delete` | Delete a specific version |
| `POST`   | `/:bucket/:key?uploads`                  | `write`  | Start a multipart upload |
| `PUT`    | `/:bucket/:key?uploadId=<id>&partNumber=<n>` | `write` | Upload a part (1 to 10000) |
| `GET`    | `/:bucket/:key?uploadId=<id>`            | `read`   | List uploaded parts |
| `POST`   | `/:bucket/:key?uploadId=<id>`            | `write`  | Complete the upload. Optional body `{"parts": [1, 2, 3]}` |
| `DELETE` | `/:bucket/:key?uploadId=<id>`            | `delete` | Abort the upload, `204` |

On a public bucket, anonymous `GET` and `HEAD` of the current object version are allowed. Requests with `versions`, `versionId` or `uploadId` still need a token.

### Upload

```sh
curl -X PUT http://localhost:8080/photos/holiday/img.jpg \
  -H "Authorization: Bearer $TOKEN" \
  --data-binary @img.jpg
```

The response is JSON with `key`, `etag`, `size` and `created_at`. A `multipart/form-data` body is rejected with `400`; send the raw bytes. When the bucket has a quota, `Content-Length` is required (`411` otherwise) and a write over the quota gets `413` `Quota exceeded`. A node short on disk space answers `507`, and a server under heavy ingest load answers `503` `Server busy, retry later`.

`POST` bodies (multipart start and completion) are limited to 1 MiB.

### Download

Downloads are served as `application/octet-stream` with `Content-Disposition: attachment` and `Accept-Ranges: bytes`. A versioned object returns its version in `X-Version-Id`. A key whose latest version is a delete marker answers `404` with `X-Delete-Marker: true`.

```sh
curl -H "Authorization: Bearer $TOKEN" \
     -H "Range: bytes=0-1023" \
     http://localhost:8080/photos/holiday/img.jpg
```

A single byte range returns `206 Partial Content` with `Content-Range`. A range Hangar cannot satisfy, or a request with several ranges, gets `416`.

### Versioning

With versioning enabled on the bucket, each `PUT` creates a new version and `DELETE` without `versionId` adds a delete marker. `DELETE` responses carry `X-Version-Id`, plus `X-Delete-Marker: true` when a marker was created.

### Object keys

The key is the percent-decoded path after the bucket name, the same way the S3 API decodes it, so both APIs address the same object. The native API rejects with `400`:

- an empty key;
- a key longer than 1024 bytes;
- a key containing control characters or `..`;
- a path with an invalid percent escape.

Next: [S3 API](/docs/reference/s3-api/).
