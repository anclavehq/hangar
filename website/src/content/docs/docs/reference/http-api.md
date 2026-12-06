---
title: Admin API
description: Endpoints of the admin API on port 8080, covering health probes, authentication, error codes and every management route.
---

The admin API manages a Hangar server: buckets and their configuration, S3 keys, encryption keys, replication, lifecycle runs, the audit log and the cluster. It listens on `[api] bind_addr`, `127.0.0.1:8080` by default, and the `hangar` CLI is its client. It does not serve objects: applications read and write data through the [S3 API](/docs/reference/s3-api/) on its own port.

Every response carries `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` and `Referrer-Policy: no-referrer`. JSON responses also carry `Content-Security-Policy: default-src 'none'`.

## Errors

Every error is JSON with the shape `{"error": "<message>", "code": "<code>"}`. The message is for people and may change between releases; branch on `code`, which is stable. The status tells what went wrong:

| Status | Meaning |
|--------|---------|
| `400` | The request is invalid: malformed JSON, a bad bucket name, a configuration that fails validation. The message says why |
| `401` | Missing, malformed or wrong admin token |
| `403` | A Public Access Block forbids the change |
| `404` | The bucket, key, target or configuration does not exist |
| `409` | The change conflicts with the current state: the bucket exists or is not empty, versioning is required, a job already runs |
| `413` | The request body is over 1 MiB |
| `429` | Too many requests or too many failed authentications, see below |
| `500` | An internal failure. The message is always `Internal server error`; the cause is in the server log |
| `501` | The KMS backend does not offer this operation |
| `502` | A replication target could not be reached |
| `503` | A dependency is unavailable (KMS, master key, replication), or the admin API is disabled |

```json
{"error": "bucket not found: photos", "code": "BucketNotFound"}
```

| Status | Codes |
|--------|-------|
| `400` | `InvalidArgument` (a value fails validation), `InvalidRequestBody` (missing body or malformed JSON), `InvalidBucketName`, `MalformedPolicy`, `PolicyTooLarge`, `VersioningRequired` (replication rules on an unversioned bucket), `TargetNotVersioned` (the replication target bucket) |
| `401` | `Unauthorized` |
| `403` | `PublicAccessBlocked`, `Forbidden` |
| `404` | `BucketNotFound`, `AccessKeyNotFound`, `UserNotFound`, `GroupNotFound`, `PolicyNotFound`, `KMSKeyNotFound`, `RemoteTargetNotFound`, `NoReplicationStream` (no enabled rule sends to the target), `LayoutNotFound`, `NodeNotInLayout`, `NoLayout`, `DriveNotFound`, `NotFound` (unknown route). An unset bucket setting answers `NoSuchBucketPolicy`, `NoSuchPublicAccessBlock`, `NoSuchCORSConfiguration`, `NoSuchEncryptionConfiguration`, `NoSuchLifecycleConfiguration`, `NoSuchLoggingConfiguration`, `NoSuchObjectLockConfiguration`, `NoSuchReplicationConfiguration`, `NoSuchTagSet` or `NoSuchWebsiteConfiguration` |
| `405` | `MethodNotAllowed` |
| `409` | `BucketExists`, `BucketNotEmpty`, `BucketHasPendingUploads`, `InvalidBucketState` (Object Lock or replication forbids the change), `VersioningRequired` (Object Lock on an unversioned bucket), `RemoteTargetExists`, `RemoteTargetInUse`, `UserExists`, `GroupExists`, `PolicyExists`, `PolicyInUse` (a user or a group still carries the policy), `KMSKeyExists`, `KMSKeyDisabled`, `RewrapInProgress`, `LifecycleRunInProgress`, `LayoutStale`, `NoLayout`, `ClusterBackupRunning`, `ClusterNodesDown`, `NoDriveSet` (the node keeps its chunks in a single directory), `DriveNotMissing`, `DriveNotEmpty`, `DriveNotMounted`, `Conflict` |
| `413` | `EntityTooLarge` |
| `429` | `TooManyRequests` |
| `500` | `InternalError` |
| `501` | `NotImplemented` |
| `502` | `TargetUnreachable` |
| `503` | `KMSUnavailable`, `MasterKeyMissing`, `ServiceNotRunning` (the lifecycle, replication or rewrap worker is stopped), `AdminAPIDisabled`, `ClusterModeDisabled`, `AuditLogDisabled`, `MetadataUnavailable` (no metadata copy of a drive set takes writes), `ServiceUnavailable` |

## Rate limits

When `[rate_limit] enabled = true`, every route except `/healthz` is limited per client IP to `[rate_limit] max` requests per `[rate_limit] window` (default `"1m"`). Over the limit, Hangar answers `429` with `Rate limit exceeded`.

Failed authentication is limited on its own, whatever `[rate_limit]` says: after 10 requests with a wrong or malformed admin token within a minute, the client IP gets `429` `Too many failed authentication attempts` with a `Retry-After` header until the minute is over. The right token is always accepted and never counts, so a blocked client that has it is not locked out. A wrong token sent to `/status` never counts either, so a monitor with a stale token cannot block the admin API. Behind a reverse proxy all clients share the proxy's address unless the proxy is listed in [`[api] trusted_proxies`](/docs/deploy/tls/#what-changes-behind-a-proxy).

## Health

| Method | Path       | Auth | Response |
|--------|------------|------|----------|
| `GET`  | `/healthz` | None | Always `200` with `{"status":"ok"}` while the process serves requests |
| `GET`  | `/status`  | Optional | `{"status":"ok","version":"..."}` (`503` with `"degraded"`), or a full health report with the admin token |

`/healthz` is the liveness probe used by `hangar healthcheck` and the Docker image.

`/status` runs the health checks for every caller. Without the admin token, it answers `200` with `{"status":"ok","version":"..."}`, or `503` with `{"status":"degraded","version":"..."}` when a check fails, without saying which one, so an unauthenticated monitor can alert on it. With `Authorization: Bearer <admin token>` (or when the admin API runs without a token, see below), it returns the health report: `status` is `ok`, or `degraded` when the database or the data directory is unavailable, or when too few drives of a [drive set](/docs/operate/drives/) remain to accept writes, or no metadata copy takes writes, with `db`, `data_dir_ok`, `disk_free_bytes`, `gc_last_tick`, `drives`, `degraded_chunks`, `go_version`, `version` and a `checks` list, always with `200`. On a drive set, `checks` has a `drives` entry that fails while a drive is not online, and a `metadata` entry that fails while a metadata copy is out of the mirror.

```sh
curl -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/status
```

## Admin authentication

Every `/admin` route requires `Authorization: Bearer <admin token>`. Set the token with `[api] admin_token` or the `HANGAR_ADMIN_TOKEN` environment variable; the environment variable wins when both are set. The token must be at least 32 characters, otherwise the server refuses to start. Generate one with `openssl rand -hex 32`.

| Situation | Result |
|-----------|--------|
| No admin token configured | `503` `Admin API disabled: no admin token configured` |
| No admin token configured and `[api] allow_unauthenticated_admin = true` | Admin API open to anyone who can reach the port. Only accepted when `bind_addr` is a loopback address such as `127.0.0.1:8080`; the server refuses to start otherwise |
| Missing or malformed `Authorization` header | `401` |
| Wrong token | `401` `Unauthorized` |
| Too many wrong tokens from one IP | `429`, see [Rate limits](#rate-limits) |

Admin request bodies are limited to 1 MiB. Changes to buckets, bucket configuration, S3 keys, SSE keys, KMS keys, replication, lifecycle runs and the cluster are recorded in the [audit log](/docs/operate/audit/) when it is enabled.

The examples below read the admin token from the shell:

```sh
export HANGAR_ADMIN_TOKEN="$(openssl rand -hex 32)"
```

## Admin: buckets

| Method   | Path                               | Body | Purpose |
|----------|------------------------------------|------|---------|
| `GET`    | `/admin/buckets`                   | | List buckets |
| `PUT`    | `/admin/buckets/:bucket`           | Optional `{"public": true}` | Create a bucket, `201`; `409` if it exists |
| `GET`    | `/admin/buckets/:bucket`           | | Bucket info, `404` if missing. On a single node it also has `"usage": {"bytes": N, "objects": N}`; cluster mode leaves it out |
| `DELETE` | `/admin/buckets/:bucket`           | | Delete a bucket. It must be empty, otherwise `409`. `?force=true` also deletes its objects, versions and pending uploads; it answers `409` on a bucket with Object Lock |
| `PUT`    | `/admin/buckets/:bucket/public`    | `{"public": true}` | Make the bucket public or private |
| `PUT`    | `/admin/buckets/:bucket/quota`     | `{"max_bytes": 0, "max_objects": 0}` | Set quotas. `0` means no limit |
| `PUT`    | `/admin/buckets/:bucket/versioning`| `{"enabled": true}` | Enable (`true`) or suspend (`false`) versioning |

A bucket object always carries `name`, `created_at`, `updated_at`, `public`, `max_bytes`, `max_objects`, `versioning_enabled`, `versioning_configured`, `object_lock_enabled`, `has_policy`, `emit_events` and `has_replication`, with `false` or `0` when unset, so the field set does not change from one bucket to the next. `public_access_block` appears once one is set, and `usage` on `GET` as described above. The list is `{"buckets": [...], "count": N}`.

```json
{"name": "photos", "created_at": 1764460800000, "updated_at": 1764460800000, "public": false, "max_bytes": 0, "max_objects": 0, "versioning_enabled": false, "versioning_configured": false, "object_lock_enabled": false, "has_policy": false, "emit_events": false, "has_replication": false}
```

Bucket names follow the AWS S3 naming rules; an invalid name gets `400`. Every route under `/admin/buckets/:bucket` answers `404` when the bucket does not exist.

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

## Admin: S3 access keys

| Method   | Path                | Purpose |
|----------|---------------------|---------|
| `POST`   | `/admin/s3keys`     | Create a key, `201` |
| `GET`    | `/admin/s3keys`     | List keys, without secrets |
| `PATCH`  | `/admin/s3keys/:id` | Replace the permissions and bucket scope of a key |
| `DELETE` | `/admin/s3keys/:id` | Delete a key, `204` |

The body of `POST` and `PATCH` is `{"permissions": [...], "buckets": [...]}`. `POST` also takes `{"user": "alice"}` to issue a key to a [user](/docs/operate/iam/), with no `permissions` or `buckets`; `PATCH` refuses a user key. `permissions` is required otherwise: `read`, `write`, `delete`, `admin` (grants the other three) and `replication` (for a replication target, see [Bucket replication](/docs/s3/replication/)). `buckets` is optional; an empty list gives access to every bucket. `PATCH` replaces both lists.

```sh
curl -X POST -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/s3keys \
  -H 'Content-Type: application/json' \
  -d '{"permissions": ["read", "write"], "buckets": ["photos"]}'
```

The response holds `access_key_id`, `secret_key`, `permissions`, `buckets`, `created_at` and, for a user key, `user`. The `secret_key` appears only in the create response. In the list response, a key whose last bucket was deleted carries `"buckets_revoked": true` and works on no bucket; a `PATCH` clears it.

## Admin: IAM users, groups and policies

See [Users, groups and policies](/docs/operate/iam/) for the concepts. Names are 1 to 64 characters among letters, digits and `+ = , . @ _ -`; an invalid name is `400 InvalidArgument`.

| Method   | Path                                       | Body | Purpose |
|----------|--------------------------------------------|------|---------|
| `POST`   | `/admin/iam/users`                         | `{"name"}` | Create a user, `201`; `409 UserExists` |
| `GET`    | `/admin/iam/users`                         | | List users: `{"users": [...], "count"}` |
| `GET`    | `/admin/iam/users/:name`                   | | Show a user: `name`, `created_at`, `disabled`, `policies`, `groups` |
| `DELETE` | `/admin/iam/users/:name`                   | | Delete the user and its access keys, `204` |
| `POST`   | `/admin/iam/users/:name/enable`, `/disable` | | Enable or disable a user |
| `PUT`    | `/admin/iam/users/:name/policies/:policy`  | | Attach a policy; attaching twice is not an error |
| `DELETE` | `/admin/iam/users/:name/policies/:policy`  | | Detach a policy; `404 NotFound` if it is not attached |
| `POST`   | `/admin/iam/groups`                        | `{"name"}` | Create a group, `201`; `409 GroupExists` |
| `GET`    | `/admin/iam/groups`, `/admin/iam/groups/:name` | | List or show groups: `name`, `created_at`, `policies`, `members` |
| `DELETE` | `/admin/iam/groups/:name`                  | | Delete a group; its members stay users |
| `PUT`    | `/admin/iam/groups/:name/members/:user`    | | Add a member |
| `DELETE` | `/admin/iam/groups/:name/members/:user`    | | Remove a member; `404 NotFound` if it is not one |
| `PUT`    | `/admin/iam/groups/:name/policies/:policy` | | Attach a policy to a group |
| `DELETE` | `/admin/iam/groups/:name/policies/:policy` | | Detach a policy from a group |
| `POST`   | `/admin/iam/policies`                      | `{"name", "document"}` | Create a policy from an identity policy document, `201`; `400 MalformedPolicy` or `PolicyTooLarge`; `409 PolicyExists` |
| `GET`    | `/admin/iam/policies`, `/admin/iam/policies/:name` | | List or show policies, with their `document` |
| `DELETE` | `/admin/iam/policies/:name`                | | Delete a policy, `204`; `409 PolicyInUse` while it is attached |

## Admin: IAM roles and sessions

See [Temporary credentials and OIDC sign-in](/docs/operate/sts/) for the concepts. The role endpoints work whether or not `[sts] enabled` is set.

| Method   | Path                                       | Body | Purpose |
|----------|--------------------------------------------|------|---------|
| `POST`   | `/admin/iam/roles`                         | `{"name", "max_session_seconds"}` | Create a role, `201`; `max_session_seconds` is 900 to 43200 and defaults to 3600; `409 RoleExists` |
| `GET`    | `/admin/iam/roles`, `/admin/iam/roles/:name` | | List or show roles: `name`, `created_at`, `policies`, `max_session_seconds`, `trust` |
| `DELETE` | `/admin/iam/roles/:name`                   | | Delete the role and its live sessions, `204` |
| `PUT`    | `/admin/iam/roles/:name/policies/:policy`  | | Attach a policy to a role; the policy then counts as in use |
| `DELETE` | `/admin/iam/roles/:name/policies/:policy`  | | Detach a policy from a role |
| `PUT`    | `/admin/iam/roles/:name/trust`             | `{"trust": [...]}` | Replace the trust list. An entry is `{"type":"user","name"}` or `{"type":"oidc","provider","claims":{"<claim>":["value"]}}`; unknown fields are `400` |
| `GET`    | `/admin/iam/sessions`                      | | List the sessions: `access_key_id`, `role`, `session_name`, `source`, `created_at`, `expires_at`. Never a secret or a token |
| `DELETE` | `/admin/iam/sessions/:id`                  | | Revoke the session whose access key ID is `:id`, `204`; `404 SessionNotFound` |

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
| `POST` | `/admin/kms/rewrap`              | `{"bucket"?}` | Start or resume the rewrap job; `202` with its status, `409` while a manual or scheduled pass runs |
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
| `POST` | `/admin/lifecycle/run` | Start a lifecycle pass on all buckets in the background; `202` with its status, `409` if one runs |
| `GET`  | `/admin/lifecycle/run` | Status of the last manual pass |
| `GET`  | `/admin/notify/status` | Delivery state of each webhook target |
| `GET`  | `/admin/audit`         | Return the most recent audit events |

The lifecycle status has `state` (`idle`, `running`, `succeeded` or `failed`), `started_at`, `finished_at`, `stats` with `buckets_scanned`, `objects_expired`, `delete_markers_removed`, `noncurrent_versions_expired` and `multiparts_aborted`, and `last_error` after a failed pass. A pass stops when the server shuts down.

`/admin/notify/status` returns `{"targets": [...]}` with, per target, `id`, `backlog`, `oldest_pending_seconds`, `delivered`, `dropped`, and `last_error` and `last_error_at` once a delivery has failed. The list is empty when no `[[notify.webhook]]` is configured. See [Event notifications](/docs/s3/event-notifications/#watch-delivery).

`/admin/audit` takes `?limit=` (default 100, capped at 1000; a non-positive or non-numeric value gets `400`). It answers `503` `Audit log disabled` when `[audit] enabled = false`. The response is `{"events": [...], "count": N}`.

## Admin: storage

| Method | Path                  | Purpose |
|--------|-----------------------|---------|
| `GET`  | `/admin/storage`      | Storage layout, drives, metadata copies and heal progress |
| `GET`  | `/admin/storage/heal` | Heal progress of the drive set |
| `POST` | `/admin/storage/heal` | Probe offline drives and request a full heal pass; `202` with the heal status |
| `POST` | `/admin/storage/drives/replace` | Take the empty directory of a missing drive as its replacement; body `{"path": "/mnt/disk2"}`, `202` with the drive |

`/admin/storage` returns `layout` (`single_directory` or `drive_set`) and `drives`, a list with, per drive, `index`, `path`, `state` (`online`, `offline`, `missing` or `healing`), `free_bytes`, `total_bytes`, and `id` and `last_error` when known. On a drive set it adds `set_id`, `data_shards`, `parity_shards`, `write_quorum`, `degraded_chunks`, `heal` and `metadata`: the configured `copies`, the `live` ones, the mirror `sequence`, and `members`, a list with, per copy, `drive`, `path`, `state` (`online`, `stale`, `missing` or `rebuilding`), `primary` for the copy that serves reads, `sequence`, `lag` and `last_error`.

The heal status has `phase` (`idle`, `degraded`, `full` or `migrating`), `full_pass_requested`, `last_full_started` and `last_full_finished`, `chunks_checked`, `pieces_repaired`, `chunks_migrated`, `failures`, `degraded_chunks` and `legacy_chunks_remain`. The storage routes that act on a drive set answer `409` `NoDriveSet` on a node without one. `drives/replace` takes the drive's absolute path on the server (`400` otherwise) and answers `404` `DriveNotFound` for a path that is not a drive of the set, `409` `DriveNotMissing` for a drive that is not missing, `DriveNotEmpty` for a directory that holds files or another drive set, and `DriveNotMounted` for a directory on its parent's filesystem while the other drives have disks of their own. Heal requests and drive replacements are recorded in the audit log. See [Multiple drives and erasure coding](/docs/operate/drives/#heal).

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
| `POST`   | `/admin/cluster/backup`           | Back up every node to `<dir>/<node id>` (JSON body `{"dir": "<absolute path>"}`); see [Back up a whole cluster](/docs/operate/backup-restore/#back-up-a-whole-cluster) |

Applying a layout whose version is not above the current one answers `409`, an invalid layout `400`. Removing or draining a node that is not in the layout answers `404`, and `409` when no layout was applied yet. A cluster backup answers `400` without an absolute `dir`, `409` `ClusterNodesDown` while a member is down and `409` `ClusterBackupRunning` while another one runs. Layout changes, node removal and drain, anti-entropy and deep-scrub runs and cluster backups are recorded in the audit log.

Next: [S3 API](/docs/reference/s3-api/).
