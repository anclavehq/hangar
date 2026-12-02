---
title: Audit log
description: Record every admin API change and server start and stop in a JSON Lines file.
---

This page shows you how to turn on the audit log, what each event contains, and how to read it back.

The audit log records every change made through the admin API, plus server start and stop, one JSON object per line. It is off by default.

## Enable

```toml
[audit]
enabled        = true
path           = ""
max_size_mb    = 100
max_backups    = 5
retention_days = 30
```

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | Turn the audit log on. |
| `path` | `<data_directory>/audit.log` | File to write. Its directory is created if missing. |
| `max_size_mb` | `100` | Rotate when the next event would push the file past this size. `0` falls back to 100. |
| `max_backups` | `5` | Rotated files to keep. `0` keeps them all. |
| `retention_days` | `30` | Delete rotated files older than this. `0` keeps them regardless of age. |

The file is created with mode `0600`. If the server cannot open it at startup, it refuses to start.

Each event is synced to disk before the admin request that triggered it returns. Events recorded at the same moment share one sync, so a slow disk does not queue every request behind its own. A failed write or sync is logged as an error with the action and the path, and the next event reopens the file, so auditing resumes once the disk is back.

Rotation renames the active file to `<path>.<unix-nanoseconds>` and starts a new one. Old files are pruned by count and age at startup and after each rotation.

## Event shape

```json
{
  "ts": 1764412980123,
  "actor": "admin",
  "actor_type": "admin",
  "action": "sse.rotate",
  "target_type": "kms_key",
  "target": "hangar-default",
  "result": "success",
  "ip": "127.0.0.1",
  "user_agent": "curl/8.6.0"
}
```

| Field | Meaning |
|---|---|
| `ts` | Unix time in milliseconds. |
| `actor`, `actor_type` | `admin` for admin API calls. For bucket changes made through the S3 API, `actor_type` is `s3key` and `actor` is the access key ID (empty for an anonymous request). Server events have `actor_type` `system` and no `actor`. |
| `action` | What happened. See the list below. |
| `target_type`, `target` | What it happened to: `bucket`, `s3key`, `iam_user`, `iam_group`, `iam_policy`, `kms_key`, `cluster_layout`, `cluster_node`, `cluster` or `system`, and its name, id or layout version. |
| `result` | `success` or `error`. On `error`, `error` carries the message. |
| `ip`, `user_agent` | Client of the admin request. |
| `request_id` | The request's `X-Request-ID` header, when the client sent one. |

Empty fields are left out of the line.

Recorded actions:

- Server: `server.start`, `server.stop`.
- Buckets: `bucket.create`, `bucket.delete`, `bucket.public`, `bucket.quota`, `bucket.versioning`.
- Bucket configuration: `cors.set`, `cors.delete`, `encryption.set`, `encryption.delete`, `lifecycle.set`, `lifecycle.delete`, `logging.set`, `logging.delete`, `objectlock.set`, `tagging.set`, `tagging.delete`, `website.set`, `website.delete`.
- Access: `s3key.create`, `s3key.update`, `s3key.delete`.
- Identity: `iam.user.create`, `iam.user.delete`, `iam.user.enable`, `iam.user.disable`, `iam.user.policy.attach`, `iam.user.policy.detach`, `iam.user.key.create`, `iam.group.create`, `iam.group.delete`, `iam.group.member.add`, `iam.group.member.remove`, `iam.group.policy.attach`, `iam.group.policy.detach`, `iam.policy.create`, `iam.policy.delete`, `iam.role.create`, `iam.role.delete`, `iam.role.policy.attach`, `iam.role.policy.detach`, `iam.role.trust.set`, `iam.session.revoke`. See [Users, groups and policies](/docs/operate/iam/).
- Temporary credentials: `sts.assume_role` and `sts.assume_role_with_web_identity`, for every issuance and every refusal. The event names the role, the session name, the access key ID of the session and, for a web identity, the provider, the subject and the claims that decided; a refusal has `result` `error` and the reason. Tokens, secrets and policies are never recorded. See [Temporary credentials and OIDC sign-in](/docs/operate/sts/).
- S3 API bucket changes: `s3.bucket.create`, `s3.bucket.delete`, and `s3.bucket.<setting>.put` or `s3.bucket.<setting>.delete` for `acl`, `cors`, `encryption`, `lifecycle`, `logging`, `notification`, `object-lock`, `policy`, `publicaccessblock`, `replication`, `requestpayment`, `tagging`, `versioning` and `website`. A refused or failed request is recorded with `result` `error` and its HTTP status.
- Encryption keys: `sse.rotate`, `kms.create`, `kms.rotate`, `kms.enable`, `kms.disable`, `kms.rewrap`.
- Jobs: `lifecycle.run`.
- Cluster: `cluster.layout.apply`, `cluster.node.remove`, `cluster.node.drain`, `cluster.anti_entropy.run`, `cluster.deep_scrub.run`.

## Read the log

With the CLI, which reads `HANGAR_ADMIN_TOKEN` and `HANGAR_SERVER` from the environment:

```sh
hangar audit tail -n 200
```

Or through the admin API:

```sh
curl -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
  'http://localhost:8080/admin/audit?limit=200'
```

Both return the most recent events of the active file, oldest first. The CLI prints them as a table, or as a JSON array with `-o json`; the API answers `{"events": [...], "count": N}`. `limit` defaults to `100` and is capped at `1000`. With the audit log off, the endpoint answers `503`. The tail reads backwards from the end of the file, so its cost depends on the number of events asked for, not on the file size.

The file itself is plain JSON Lines, so `jq` works on it:

```sh
jq -c 'select(.action == "sse.rotate")' data/audit.log
```

## Limits

- Cluster operations (layout changes, node drain and removal, anti-entropy and deep-scrub runs) are not audited.
- Object reads and writes are not audited. For per-request records use [bucket access logging](/docs/s3/bucket-logging/), and for traffic volume the [metrics](/docs/operate/metrics/).
- The tail endpoint reads the active file only. Rotated files are read from disk.
- In cluster mode, each node writes its own audit log for the admin calls it receives.

## Next

Expose Prometheus metrics: [Metrics](/docs/operate/metrics/).
