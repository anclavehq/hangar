---
title: Changelog
description: User-facing changes in each Hangar release, newest first.
---

Each section lists the features and fixes of one release, newest first. Release binaries and images are on [GitHub](https://github.com/anclavehq/hangar/releases).

## v0.19.0 (2027-01-01)

### Breaking

- Cluster protocol version 3. Nodes still upgrade from 0.18 one at a time. Once every node runs this release, the cluster refuses nodes on older releases, so a single node can no longer go back to 0.18. See [Upgrade](/docs/cluster/operations/#upgrade).

### Security

- In cluster mode, both nodes prove that they hold the shared secret on each new connection, by answering a random challenge. Before, only the node that connected proved it, and a host able to capture its handshake could reuse it within 30 seconds to log in to another node. A host that took over the address of a node could also pose as that node. Both are refused once every node runs this release.
- `tls_bind_node_id` also checks the certificate of the node that answers. It only checked the node that connects. A node also ignores a heartbeat that names another node than the one it connected to.
- The cluster port closes a connection that has not authenticated after 10 seconds.

### Fixes

- Two nodes on this release no longer refuse each other when their clocks differ by more than 30 seconds. Keep NTP running: the later change to a record still wins by clock.
- A node logs why it cannot connect to another node. It used to retry without a message.

## v0.18.2 (2027-01-01)

### Breaking

- Browser uploads (`POST` with a form) need the file last, as in S3. Fields after the file are ignored, the fields before it are limited to 64 KiB, and the file to 5 GiB. See [POST policy](/docs/s3/post-policy/#form-fields).
- A bucket or object setting sent as XML or JSON through the S3 API is limited to 1 MiB instead of 8 MiB. `DeleteObjects` and `CompleteMultipartUpload` keep 8 MiB.
- A presigned URL no longer accepts `X-Hangar-*` headers it does not sign.
- In cluster mode, an upload of more than about 129,000 chunks (500 GiB with the default `chunk_size`) to a versioned bucket fails. See [Limits](/docs/cluster/overview/#limits).

### Security

- An upload whose SHA-256, `Content-MD5` or `x-amz-checksum-*` does not match is refused at every size. `PutObject` and `UploadPart` accepted it when the body ended exactly at the end of a read block, such as any multiple of 256 KiB. An upload cut before its end is refused too. Requests with an XML or JSON body, such as `DeleteObjects` and `PutBucketPolicy`, check these digests as well.
- Browser uploads check the signature and the policy before reading the file, so a request without valid credentials no longer fills the temporary disk or the memory.
- A replication write can no longer replace a version under Object Lock retention or legal hold, or put a delete marker in its place.
- The `replication` permission and the Governance-mode bypass of an `admin` key apply only to the buckets the key can access. A replication write to another bucket gets `403 AccessDenied`.
- `/bucket//` names the object `/`, not the bucket: a permission on objects no longer reaches bucket operations such as `?versions` or `?cors`.
- Work that goes on after a request, such as hashing, access logging and replication, no longer risks using the bucket name of a later request.
- In cluster mode, a record too large to copy to the other nodes is refused instead of blocking every later settings change, access key revocations included. A node on this release also copies such a record when an older release stored it, so a blocked cluster recovers once every node is upgraded.

## v0.18.1 (2026-12-14)

### Fixes

- Under a sustained mix of small uploads and reads, uploads no longer stop for several seconds at a time while the metadata store writes its in-memory buffer to disk. The buffer now takes 1/16 of the Go memory limit, from 4 MiB to 32 MiB, split between the metadata copies of a drive set, and 32 MiB with no limit. It used to be 4 MiB. See [Memory](/docs/configure/configuration/#memory).

## v0.18.0 (2026-12-06)

### Breaking

- Cluster mode acknowledges an upload only once its data survives one more failure: two copies of each replicated chunk, written to both nodes in parallel, or `k + 1` shards of an erasure-coded chunk (all `k + m` when `m` is 1). It used to return after one copy or `k` shards, so losing the node that held them lost the upload. An upload that reuses a chunk already stored first rewrites its missing copies or shards. When the cluster cannot store enough, the upload fails with `503 ServiceUnavailable`, which S3 clients retry. A two-node cluster with one node down now refuses uploads until the node returns, and an erasure-coded cluster refuses them once more than `m - 1` of a chunk's nodes are down; reads keep working in both cases. See [How data is protected](/docs/cluster/overview/#how-data-is-protected).
- Object metadata in cluster mode is stored on more nodes and acknowledged at a quorum: three copies, two of which must store each write, on a replicated cluster of three nodes or more, and enough copies to survive `m` node losses with erasure coding. It used to be acknowledged by one node, so losing that node lost the object, and a node going down moved the metadata of its objects to nodes that did not have it. A read now needs a quorum of copies too: a node left alone in a three-node cluster answers `503 ServiceUnavailable` instead of serving metadata that may be out of date. See [Object metadata](/docs/cluster/overview/#object-metadata).
- Cluster protocol version 2: a node of this release refuses peers of earlier releases. Stop every node, upgrade them all, then start them. From this release on, each node announces the range of versions it speaks and two nodes use the highest one they share, so later upgrades go one node at a time. `hangar cluster status` shows the version of each node and the one the whole cluster speaks. See [Upgrade](/docs/cluster/operations/#upgrade). On that first start each node waits for a full resync of the cluster-wide settings from a peer before it opens its S3 and admin ports.

### Features

- `hangar backup create --cluster` backs up a running cluster: every node pauses its chunk deletions, stages a checkpoint of its metadata and hard links of its chunks within seconds, resumes, then copies its part to `<dir>/<node id>`. S3 traffic never stops. Nodes restored from the same cluster backup accept each other's copies, so a whole cluster restores and starts with no live peer and no `resync_wait`. A restore refuses a part whose node differs from the configured `node_id`. See [Back up a whole cluster](/docs/operate/backup-restore/#back-up-a-whole-cluster).

### Fixes

- A cluster node that was down no longer keeps accepting an S3 key, IAM user, group, policy, role or session deleted meanwhile, and its restart no longer brings back an older copy of a record changed meanwhile, such as an access key before an `access-key update` narrowed it. Cluster-wide settings are now copied through an ordered log that every node pulls, deletions of settings are kept as tombstones that are never removed, the log is kept for the new `[cluster] log_retention` (7 days by default), and a node away longer resynchronises from a peer before serving; set the new `[cluster] resync_wait` to let it serve stale settings after a delay when no peer can answer. A store restored with `hangar backup restore` starts a new replication log, so peers resynchronise from it instead of skipping its new changes, and resynchronises from a peer before it serves or lets peers copy from it, so it cannot bring back an S3 key or IAM record deleted since the backup. A node that stopped without a clean shutdown also starts a new log, since it may have lost changes its peers already copied. See [Cluster-wide settings](/docs/cluster/overview/#cluster-wide-settings).
- A cluster node refuses a heartbeat, a replication pull or a join that names another node than the one its connection authenticated as. The new `[cluster] tls_bind_node_id` also requires each peer's TLS certificate to name its `node_id`. See [Encrypt cluster traffic](/docs/cluster/setup/#encrypt-cluster-traffic).
- When two nodes apply different layouts at the same version, every node now switches to the same one instead of each keeping its own.
- A cluster upload that reuses a stored chunk no longer copies a damaged copy to restore its missing copies, and a copy idle for a day is checked before it counts, so a damaged one is replaced from a sound copy.
- `CopyObject` in cluster mode restores the missing copies of the chunks it reuses, like an upload, instead of only checking that one copy exists.
- Reading an object whose metadata too few nodes can answer for returns `503 ServiceUnavailable` instead of `404 NoSuchKey`, so clients retry instead of taking the object for deleted.
- A browser upload (`POST` with a form) that fails because too few drives are online answers `503 ServiceUnavailable` instead of `500 InternalError`, like `PutObject`.
- `ListObjects`, `ListObjectsV2`, lifecycle expiration and bucket deletion in cluster mode see every object of the bucket, not only the ones whose metadata the answering node holds. They merge the copies of every node, keep the latest, and answer `503 ServiceUnavailable` when too many nodes are down. Deleting a bucket with `--force` deletes its objects on every node, so they no longer come back when the bucket is recreated.
- Adding nodes to a cluster no longer makes objects unreadable or missing from listings while their metadata and chunks move to the new nodes: each node hands its copies to their new owners and reports it, reads ask every node until all of them have, and a chunk not yet moved is read from the nodes that hold it. A reconnecting node replays every metadata write it missed within `log_retention`, where it used to stop at 1000 writes and 24 hours, and runs a full metadata sync at once when a peer's log no longer holds them. An hourly sync also brings every metadata copy up to date. See [Object metadata](/docs/cluster/overview/#object-metadata).
- A node restored from a backup no longer brings back objects deleted since: it serves none of its object metadata until the other owners have answered for each record, and drops the records none of them holds.
- A node that was down no longer keeps a completed or aborted multipart upload, or a deleted object version, forever: these records now leave tombstones, removed once older than `log_retention` and held by every node, and a node restored from a backup drops the ones its peer lacks.
- Bucket quotas and the usage shown by `hangar bucket get` count the objects of the whole cluster instead of the copies on the answering node. Each write adds its exact change to a cluster-wide count, recounted each hour by the leader.
- Writes to one object are serialised across a cluster by a lease on the key, held by a majority of its metadata owners: a tag, retention or legal hold change on one node no longer undoes an upload made on another at the same moment, concurrent versioned uploads no longer drop a version, and `If-Match` and `If-None-Match` hold across nodes.
- `hangar kms rewrap` runs in cluster mode. Its progress is visible from every node, and another node resumes it when the node running it goes down.
- Objects stored under a percent-escaped key by releases up to v0.15.0 are renamed to their decoded key in cluster mode too, as a single node already does.
- Draining a node under erasure coding moves its shards to the other nodes, so a drained node ends up empty. It used to keep receiving shards.
- `k` and `m` of an erasure-coded cluster can change, and erasure coding can be turned off, with a rolling restart: the cluster switches once every node is configured with the new values, keeps reading chunks stored with the earlier ones, and anti-entropy stores them again. The values in use are recorded in the layout and shown by `hangar cluster status` as `erasure_coding`. A cluster whose nodes disagree on `k` and `m` keeps the recorded values instead of each node using its own. See [Change erasure coding](/docs/cluster/operations/#change-erasure-coding).
- Garbage collection runs in cluster mode. Space held by deleted and overwritten objects was never reclaimed on a cluster. See [Background work](/docs/cluster/overview/#background-work).
- Cluster uploads under concurrent load no longer fail with `503 ServiceUnavailable` now and then. Ending a call that streamed a chunk to a peer closed the connection the next calls to that peer shared, and those calls failed with `context canceled`; about one upload in ten was refused this way on a busy two-node cluster, hidden from most clients by their retries. Every stream to a peer is now closed before its call ends, a call canceled midway no longer closes the connection, and a metadata record or chunk whose connection closed under it is sent again once.
- A cluster node rolled back to a disk or VM snapshot is detected from the marks its peers keep, and checked like a restored backup instead of serving records deleted since the snapshot.

## v0.17.2 (2026-12-06)

### Fixed

- Deleting a bucket with many objects with `--force` no longer floods the other nodes: cluster-wide records are sent to each node in order, one at a time, so every delete reaches the other nodes and other cluster traffic is not stalled for seconds. A delete can no longer reach a node after a later write of the same record. A node that falls more than 65,536 changes behind misses the excess, with a warning in the log, until it restarts and pulls a full copy.
- Cluster anti-entropy no longer drops a chunk copy from a draining node while an owner is down: the node keeps its copy until enough owners are up to hold every replica.
- With erasure coding, anti-entropy no longer re-encodes and re-sends every shard of a chunk written before erasure coding on each pass while a shard owner is down. It sends only the missing shards, skips owners that are down, and keeps the whole chunk until every shard is placed.
- A node acknowledges a layout change from a peer right away and fetches the new layout in the background, instead of holding the peer's connection for up to 5 seconds. A local copy of a layout that fails its signature check is replaced with the copy from a peer instead of blocking every catch-up.

## v0.17.1 (2026-12-06)

### Fixed

- Cluster anti-entropy no longer leaves a chunk with a single copy: a node that holds a chunk it does not own first sends it to every owner that lacks it, and deletes its copy only once all owners have it. With erasure coding, a chunk written before erasure coding is kept whole until every shard, parity included, is placed.
- A node no longer misses or rolls back a layout change: it adopts only a newer layout, fetches a layout it was told about but did not receive, picks up a newer layout from a peer's heartbeat, and applies the layout it pulls when it starts.
- Completing or aborting a multipart upload, and deleting a bucket with `--force`, now remove the upload and version records on every node instead of only on the node that served the request.

## v0.17.0 (2026-12-06)

This release removes the names 0.16 deprecated and refuses ambiguous S3 requests: follow [Upgrading to 0.17](/docs/deploy/upgrade-0-17/) before you upgrade.

### Added

- Identity management: named users, groups and identity policies in the AWS policy language. Issue an access key to a user with `hangar access-key create --user`; its rights come only from the policies of the user and of its groups, combined with the bucket policy (an explicit `Deny` wins, then any `Allow`). Manage them with `hangar iam user|group|policy` and the `/admin/iam` admin API; every change is audited. Access keys created with `--perm` work as before. See [Users, groups and policies](/docs/operate/iam/).
- STS and OIDC sign-in: roles with identity policies and a trust list, `AssumeRole` for IAM users and `AssumeRoleWithWebIdentity` for the users of an OpenID Connect provider (Keycloak, Entra ID, Okta, Google), both on the S3 listener, in the AWS STS wire format. The credentials are short-lived (15 minutes to 12 hours), carry an `X-Amz-Security-Token`, can be narrowed with an inline session policy, and are decided by the same engine as user keys. Providers are set in `[[sts.oidc]]`, off unless `[sts] enabled = true`. Manage roles with `hangar iam role`, list and revoke sessions with `hangar iam session`; every issuance and change is audited. See [Temporary credentials and OIDC sign-in](/docs/operate/sts/).
- STS `GetCallerIdentity`: `aws sts get-caller-identity` names the caller of any signed request, access key, IAM user or session, with its `Arn` and `UserId`.
- Bucket Ownership Controls: `GetBucketOwnershipControls`, `PutBucketOwnershipControls` and `DeleteBucketOwnershipControls` store and return the rule, so tools that set it on every bucket, such as Terraform's `aws_s3_bucket_ownership_controls`, work. It changes no behaviour.
- Bucket Analytics, Inventory and Metrics configurations are stored and returned instead of answering `501 NotImplemented`. Hangar produces no export, report or metrics from them, so they only keep tools that set them on every bucket from failing.
- `PutBucketAcl` accepts the `public-read` canned ACL: it makes the bucket public, like `hangar bucket public`, and `private` makes it private again. It needs an access key with the `admin` permission and the public access block still applies. `GetBucketAcl` shows the `AllUsers` read grant of a public bucket. Object ACLs stay limited to `private`.
- Releases are signed with Sigstore (the image and `SHA256SUMS`), carry a build provenance attestation and an SPDX software bill of materials, and the image is published with its own provenance and SBOM. See [Verify a release](/docs/deploy/verify/). Dependabot proposes dependency updates, the lint step runs `gosec`, and `SECURITY.md` says how to report a vulnerability.
- [FIPS 140 mode](/docs/deploy/fips/): run with `GODEBUG=fips140=on` to restrict the Go cryptography to approved algorithms.

### Breaking

- A request that names two subresources (`?tagging&retention`), or carries an empty `uploadId`, `versionId` or `partNumber`, is refused with `400`. The action a bucket policy was checked against could differ from the action that ran, so a policy could be bypassed. No S3 client sends such requests.
- The configuration names deprecated in 0.16 are no longer read: `[garbage_collection] interval_hours`, `[scrub] interval_hours`, `[lifecycle] interval_hours`, `[rate_limit] window_sec`, `[security] master_key_b64`, `[cluster] listen` and `[cluster] heartbeat_ms`. The server refuses a file that still sets one and names the replacement in the error. Run `hangar config check` before you upgrade, see [Configuration](/docs/configure/configuration/#removed-names).
- The commands deprecated in 0.16 are removed and fail with a usage error: `hangar s3keys` (use `hangar access-key`), `hangar sse list|rotate` (use `hangar kms key get|rotate`), the pre-release `hangar kms create|list|show|rotate|enable|disable` (use `hangar kms key ...`), a bare `hangar kms rewrap` (use `kms rewrap start`), `hangar bucket remote ...` and `hangar bucket replication ...` (use `hangar replication target ...` and `hangar replication rule ...`), `hangar bucket lifecycle run` (use `hangar lifecycle run start|status`), `hangar bucket object-lock enable` (use `set`), `hangar cluster layout show` (use `get`) and `hangar cluster init --listen` (use `--bind-addr`).

## v0.16.0 (2026-11-30)

This release reworks the CLI, the configuration and the admin API, and removes the native data plane and bucket tokens. Most changes need an action from you before or right after you upgrade: follow [Upgrading to 0.16](/docs/deploy/upgrade/) to move a 0.15 server, and read the Breaking list below for the details. Deprecated command and configuration names still work in this release, with a warning, and are removed in v0.17.

### Breaking

- The CLI is rebuilt as noun then verb (`list`, `get`, `create`, `update`, `delete`, `set`, `enable`, `disable`, `start`, `status`). Renamed commands, with their replacement: `hangar s3keys` becomes `hangar access-key` (with a new `get`); `hangar bucket remote add|list|remove` becomes `hangar replication target add|list|delete`; `hangar bucket replication set|get|delete` becomes `hangar replication rule set|get|delete`, and `bucket replication resync|status` becomes `hangar replication resync|status`; `hangar bucket lifecycle run` and `run status` become `hangar lifecycle run start|status`; `hangar kms create|list|show|rotate|enable|disable` becomes `hangar kms key create|list|get|rotate|enable|disable`; `hangar kms rewrap` becomes `hangar kms rewrap start`; `hangar bucket object-lock enable` becomes `bucket object-lock set`; `hangar cluster layout show` becomes `cluster layout get`. `s3keys`, `bucket remote`, `bucket replication`, `bucket lifecycle run`, `bucket object-lock enable`, the old `kms` verbs, a bare `kms rewrap`, `cluster layout show` and `sse` still run until v0.17, hidden, with a deprecation notice on stderr; `s3keys update` keeps its old meaning, where leaving out `--bucket` gives the key every bucket.
- `hangar sse list` and `hangar sse rotate` are replaced by `hangar kms key get <default key>` and `hangar kms key rotate <default key>` (`hangar-default` unless `[kms] default_key` says otherwise). Both still run until v0.17, hidden, with a deprecation notice.
- Per-bucket settings take `get`, `set` and `delete`: `hangar bucket versioning <bucket> --status enabled|suspended` becomes `bucket versioning enable|suspend <bucket>` (plus `get`); `hangar bucket public <bucket> [--off]` becomes `bucket public set <bucket> --enabled=true|false` (plus `get`); `hangar bucket quota <bucket> --max-bytes N --max-objects N` becomes `bucket quota set <bucket>`, where a limit you do not pass keeps its value (plus `get` and `delete`).
- JSON documents are read with `--file`, `-f`, and `-f -` reads stdin, for `bucket policy set` (which took `--file` only), `bucket cors set`, `bucket lifecycle set`, `replication rule set` and `cluster layout apply` (which took a positional path). `hangar backup create -o <dir>` becomes `backup create <dir>` and `backup restore -i <dir>` becomes `backup restore <dir>`; `hangar cluster init -o <file>` becomes `cluster init --out <file>`, since `-o` is now the global `--output`.
- `bucket public-access-block set` keeps the settings you do not pass instead of resetting them to `false`; pass `--block-public-acls=false` to turn one off. `access-key update` changes only what you pass: `--perm` alone keeps the bucket scope, `--bucket` alone keeps the permissions, and `--all-buckets` lifts the scope.
- CLI output is a table or a key/value block by default instead of a label followed by JSON. Scripts that parse the output must add `-o json` (or set `HANGAR_OUTPUT=json`), which prints exactly one JSON document on stdout: an array for a list, the API object otherwise, and `{"deleted": "<id>"}` for a delete. Errors print `error: <message>` and often a `hint:` line on stderr, or `{"error": {"code", "message", "hint"}}` with `-o json`.
- CLI exit codes say what failed: `1` error, `2` usage, `3` not found, `4` conflict, `5` authentication or permission, `6` server unavailable. Every failure used to exit `1`.
- Deletes, `kms key disable`, `cluster node remove`, `storage drive replace` and `backup restore` ask for confirmation on a terminal and, without one, refuse with exit code `2` unless you pass `--yes`. Add `--yes` to scripts that run them.
- The CLI's default server is `http://127.0.0.1:8080` instead of `http://localhost:8080`.
- The S3 API is on by default on `:9000` for a new data directory. A server that should not serve S3 needs `[s3] enabled = false` or `HANGAR_S3_ENABLED=false`. A data directory that already holds a database keeps the old default: unless `[s3] enabled` or `HANGAR_S3_ENABLED` is set, the S3 API stays off and startup logs a warning; set `enabled = true` to turn it on. A `config.toml` written by an older first start sets `enabled = false` explicitly: change it to `true` to serve S3.
- The lifecycle scheduler is on by default for a new data directory and applies bucket lifecycle rules once a day; buckets without rules cost one metadata read per pass. Set `[lifecycle] enabled = false` to keep rules from running. A data directory that already holds a database keeps the old default: unless `[lifecycle] enabled` or `HANGAR_LIFECYCLE_ENABLED` is set, the scheduler stays off and startup logs a warning; set `enabled = true` to turn it on. An older generated `config.toml` sets `enabled = false` explicitly.
- Unknown keys in `config.toml` stop the server with an error that names the key and suggests the closest valid one, instead of being ignored. Run `hangar config check` before you upgrade and fix or remove what it reports.
- A missing `config.toml` is no longer written on first start. The server runs with the defaults and logs it; `hangar config init` writes a short commented file if you want one.
- When no admin token or master key is provided, `hangar server` generates them on first start into `<data_directory>/secrets/admin-token` and `master-key` (directory `0700`, files `0600`) and prints the token once. The admin API is therefore enabled with that token instead of answering `503`, SSE-S3 works with the built-in KMS, and new S3 key secrets are stored encrypted. A configured token or key always wins and nothing is generated. No master key is generated in cluster mode, nor for a data directory that already holds a database: an existing server without a master key keeps running without one. No admin token is generated with `allow_unauthenticated_admin = true`. To keep the master key out of the data directory, move the content of `secrets/master-key` to `HANGAR_MASTER_KEY` or `HANGAR_MASTER_KEY_FILE`.
- The Docker image sets `HANGAR_DATA_DIRECTORY=/data` and `HANGAR_API_BIND_ADDR=0.0.0.0:8080` and exposes `9000`: data lives in `/data` instead of `/data/data`, and the admin API is reachable through `-p 127.0.0.1:8080:8080` without a config. A volume laid out the old way makes the server refuse to start with an error naming `/data/data`; set `HANGAR_DATA_DIRECTORY=/data/data` or move the contents of `/data/data` up one level. These variables win over the file, so change them with `-e`.
- Durations are strings. Deprecated names, still loaded with a warning until v0.17: `[garbage_collection] interval_hours` becomes `[gc] interval = "24h"`, `[scrub] interval_hours` becomes `[scrub] interval`, `[lifecycle] interval_hours` becomes `[lifecycle] interval`, `[rate_limit] window_sec` becomes `[rate_limit] window = "1m"`, `[cluster] heartbeat_ms` becomes `[cluster] heartbeat = "500ms"`. Setting an old name and its new name together is an error. An old name set to `0` keeps its old meaning: the 24 hour default for `[lifecycle] interval_hours`, no scheduled scrub for `[scrub] interval_hours`. `[replication] heal_interval` no longer accepts a bare number.
- `[security] master_key_b64` is renamed `master_key` and `[cluster] listen` is renamed `bind_addr`; the old names load with a warning until v0.17. `hangar cluster init` writes `bind_addr` and takes `--bind-addr` (`--listen` still works).
- The native HTTP data plane is removed. `GET /:bucket`, `GET`, `HEAD`, `PUT`, `POST` and `DELETE` on `/:bucket/:key` (uploads, downloads, listings, versions and multipart uploads on port 8080) answer `404`. Move scripts and applications to the S3 API on its own port with an S3 key; `aws s3 cp`, `rclone` or any S3 SDK do the same jobs.
- Bucket tokens are removed with `hangar tokens` and `/admin/buckets/:bucket/tokens`. Tokens stored by earlier releases are deleted at the first start, which logs how many were removed. Replace each token with an S3 key restricted to its bucket and permissions: `hangar access-key create -p read,write -b <bucket>`.
- `[api] bind_addr` defaults to `127.0.0.1:8080` instead of `:8080`, so the admin API no longer listens on every interface. To reach it from another host, set `bind_addr = "0.0.0.0:8080"` (or a private address) and keep an admin token. The Docker image binds `0.0.0.0:8080` inside the container; publish it as `-p 127.0.0.1:8080:8080`.
- The admin token must be at least 32 characters, otherwise the server refuses to start. Generate one with `openssl rand -hex 32` and update `[api] admin_token` or `HANGAR_ADMIN_TOKEN` and your CLI environment.
- `allow_unauthenticated_admin = true` is refused at startup unless `[api] bind_addr` is a loopback address. Bind the admin API to `127.0.0.1` or set an admin token.
- Admin API status codes follow the error: a missing bucket, key or configuration answers `404` (it was `400` on several routes), an existing or non-empty bucket and other state conflicts answer `409` (was `400`), validation failures keep `400` with their message, and internal failures answer `500` with `Internal server error` instead of the raw error as `400`. The body stays `{"error": "..."}`. Scripts that matched `400` for these cases must match the new codes.
- `POST /admin/lifecycle/run` starts the pass in the background and answers `202` with its status instead of waiting and returning the statistics; a second start while one runs, or while the scheduled pass runs, answers `409`, and the scheduler skips a tick that comes during a manual run. Read the result with `GET /admin/lifecycle/run` or `hangar lifecycle run status`. The statistics fields are now snake case (`objects_expired` instead of `ObjectsExpired`).
- Anonymous `GET /status` answers only `{"status":"ok","version":"..."}`, or `503` with `{"status":"degraded","version":"..."}` when a health check fails. Send the admin token as `Authorization: Bearer` to get the health report; the token is checked in constant time and a token without the `Bearer` scheme is no longer accepted.
- `hangar sse activate` and `PUT /admin/sse/keys/:id/activate` are removed; the KMS default key is the active key. `GET /admin/sse/keys` now returns `{"default_key": {...}, "keys": [...]}`, where `default_key` describes the KMS default key and `keys` lists the legacy keyring entries with `id` and `created_at` only, instead of `{"keys": [...]}` with an active flag per entry. `POST /admin/sse/keys/rotate` also returns `latest_version`.

### Features

- One node can spread its chunks over several local drives with erasure coding. List them in `[storage] drives` (or `HANGAR_STORAGE_DRIVES`) and choose `[storage] parity`: every chunk is split into data and parity shards, one per drive, each with its own checksum, small chunks are stored as whole copies, and the node keeps serving its data with `parity` drives lost. Writes are acknowledged once one shard more than needed to read is on disk; missing shards are rewritten by a background healer. A failed drive is replaced only on request, with `hangar storage drive replace <path>`, which refuses a directory that is not empty or not on a mounted disk of its own, then refilled. The default parity is 1 for 2 or 3 drives and at least 2 from 4 drives, so a node keeps writing with a drive down. `hangar storage status`, `hangar storage heal start|status`, `GET /admin/storage`, `/admin/storage/heal` and `POST /admin/storage/drives/replace`, the `hangar_drive_*` and `hangar_ec_degraded_chunks` metrics, and the scrub, garbage collection, disk safeguards and backups cover the drives. An existing node moves its chunks onto new drives in the background. A drive nested inside `data_directory`, or containing it, is refused. See [Multiple drives and erasure coding](/docs/operate/drives/).
- On a drive set, the metadata store is mirrored synchronously on the drives instead of living in `data_directory`: `[storage] metadata_copies` (default 3, or 2 with two drives) of the first drives each hold a full copy in `<drive>/.hangar/meta`, and every write is acknowledged only once all copies in the mirror hold it, so objects up to 128 KiB, access keys and KMS keys survive the loss of `metadata_copies - 1` of those drives. A copy that fails, or whose drive goes away, leaves the mirror while writes go on, and is rebuilt in the background without stopping writes once its drive is back or replaced; copies behind the others are rebuilt at startup, and a start where only outdated copies are reachable is refused instead of rolling back. `hangar storage status`, `GET /admin/storage` (`metadata`), the `/status` `metadata` check and the `hangar_metadata_copy_online` and `hangar_metadata_copy_lag` metrics show the copies; writes with no copy left answer `503` (`MetadataUnavailable` on the admin API) until the drives of the copies that took the last write answer again, without a restart. An existing `<data_directory>/store` is copied onto the drives at the first start with `drives` and kept as `store.migrated-<date>`. Generated secrets are also written to `<drive>/.hangar/secrets` on every drive. Backups take the store from the most recent copy, whatever order `drives` lists the drives in, and restores put it in `data_directory` for the next start to copy onto the drives, and the disk safeguards keep their metadata reserve on every drive that holds a copy. See [Metadata protection](/docs/operate/drives/#metadata-protection).
- Global CLI flags `--server`, `-s`, `--token`, `--output`, `-o` (`table` or `json`), `--yes`, `-y`, `--timeout`, `--ca-file` for an https admin API signed by a private CA, and `--no-color` (or `NO_COLOR`).
- `hangar version`, `hangar completion bash|zsh|fish|powershell`, a usage line and examples in every command's `--help`, and a [CLI reference](/docs/reference/cli/) generated from the commands.
- Admin API errors carry a stable `code` next to the message, such as `{"error": "bucket not found: photos", "code": "BucketNotFound"}`; see the [code list](/docs/reference/http-api/#errors). The CLI picks its hints from the code.
- `GET /admin/buckets/:bucket` returns the bucket's `usage` (`bytes` and `objects`) on a single node, and `hangar bucket get` shows it.
- Every configuration key can be set from the environment as `HANGAR_<SECTION>_<KEY>` (`HANGAR_KMS_VAULT_ENDPOINT`, `HANGAR_CLUSTER_SEEDS=a,b`), with clear errors for values that do not parse and a warning when a variable overrides the file. Secrets also take a `_FILE` variant (`HANGAR_ADMIN_TOKEN_FILE`, `HANGAR_MASTER_KEY_FILE`, `HANGAR_CLUSTER_SHARED_SECRET_B64_FILE`) for Docker and Kubernetes secrets.
- `hangar config init`, `hangar config check` and `hangar config show` write a commented starter file, validate the configuration without starting the server, and print the effective configuration with secrets redacted and the source of each value.
- The CLI reads the admin token from `HANGAR_ADMIN_TOKEN_FILE`, or, for a loopback server URL, from the generated `secrets/admin-token` under `HANGAR_DATA_DIRECTORY` (default `data`), so `docker exec hangar hangar <command>` works without passing the token.
- `hangar backup create` copies `<data_directory>/secrets` and `backup restore` puts it back, so a restored server keeps its generated master key.
- Failed admin authentication is throttled per client IP: after 10 failures within a minute the IP gets `429` with `Retry-After` until the minute ends, independently of `[rate_limit]`. The right token is always accepted, even from a throttled IP, and a wrong token on `/status` is not counted.
- `[api] trusted_proxies` (`HANGAR_API_TRUSTED_PROXIES`) lists reverse proxies whose `X-Forwarded-For` and `X-Forwarded-Proto` headers are read on the admin API and the S3 API, for rate limits, failed-authentication throttling, `aws:SourceIp` and `aws:SecureTransport`, the audit log and bucket access logs. `X-Forwarded-Proto` from any other peer is no longer trusted for `aws:SecureTransport` and website redirects.
- Bucket replication to Hangar or any S3-compatible store: remote targets declared with `hangar replication target add` whose secret keys are sealed through the KMS backend (no master key needed with Vault or KES; secrets sealed with the master key are re-sealed on first use), AWS replication rules through `PutBucketReplication` (S3 keys with the `admin` permission only) and `hangar replication rule set`, every version and optionally delete markers and version deletions sent in order, `x-amz-replication-status`, version ids kept on Hangar targets, resync of missing versions, `GET /admin/replication/status`, a heal pass that resends versions left `PENDING` or `FAILED` and version deletions not acknowledged, with a per-change backoff up to a day, `[replication] concurrency`, `queue_limit` and `heal_interval`, `hangar_replication_backlog`, `hangar_replication_oldest_pending_seconds` and `hangar_replication_pending_deletes` gauges and `hangar_replication_completed_total`, `_failed_total`, `_skipped_ssec_total` and `_bytes_sent_total` counters.
- SSE-S3 and SSE-KMS use envelope encryption with pluggable KMS backends (the built-in KMS, HashiCorp Vault Transit with token or AppRole auth, MinIO KES over mTLS) selected under `[kms]`; data keys are bound to their object and encryption context, keys rotate with `hangar kms key rotate`, `hangar kms rewrap start` re-seals stored data keys, an unreachable KMS answers `503`, and existing objects stay readable.
- Bucket creation, deletion and configuration changes made through the S3 API are written to the audit log.
- SSE-KMS (`aws:kms`) with named keys managed by Hangar, including bucket default encryption with `KMSMasterKeyID` and `BucketKeyEnabled`, admin API routes under `/admin/kms/keys` and `hangar kms key create|list|get|rotate|enable|disable` commands.
- Bucket event notifications (`PutBucketNotificationConfiguration`, `GetBucketNotificationConfiguration`) delivered to webhooks declared under `[[notify.webhook]]`, in the AWS S3 event format, at least once and in order per bucket, with `GET /admin/notify/status` and `hangar_notify_*` metrics.
- Bucket policies (`PutBucketPolicy`, `GetBucketPolicy`, `DeleteBucketPolicy`, `GetBucketPolicyStatus`) and per-bucket Public Access Block, with admin API routes and `hangar bucket policy` and `hangar bucket public-access-block` commands.
- Conditional deletes: `DeleteObject` honours `If-Match` and `DeleteObjects` honours a per-key `ETag`, with `412 PreconditionFailed` and `404 NoSuchKey` as on AWS S3.
- `CreateBucket` honours `x-amz-bucket-object-lock-enabled: true` and creates the bucket with versioning and Object Lock enabled.
- Lifecycle rules filter on tags, object size and `And`, and support `Expiration.Date`, `ExpiredObjectDeleteMarker`, `NoncurrentVersionExpiration` and per-rule `AbortIncompleteMultipartUpload`. A tag-only rule no longer expires every object, every matching rule now applies instead of only the longest prefix, and transitions are rejected with `400 InvalidStorageClass`.
- Static website hosting supports `RedirectAllRequestsTo`, routing rules and the `x-amz-website-redirect-location` object header; index and error documents honour `Range`, conditional headers and `Cache-Control`, `HEAD` resolves index documents, and a directory path without its trailing slash redirects to it.
- `hangar healthcheck` command and an unauthenticated `GET /healthz` probe; the Docker image is now a minimal scratch-based image that uses it.
- CRC64NVME checksums.
- Object keys are percent-decoded as on AWS S3. Single-node servers migrate keys stored in escaped form on first start; when both forms exist, both objects are kept.
- Per-bucket usage is tracked continuously, so quota checks no longer scan the bucket.
- Storage stalls and background errors are logged.

### Changes

- Release binaries and images are built with Go 1.27.4, and the Go dependencies are on their latest releases, including `golang.org/x/crypto` 0.59.0 and `fasthttp` 1.81.0.
- On Linux, downloads ask the kernel to read chunk files ahead in 512 KiB requests instead of its own 128 KiB readahead, so cold reads on a drive limited in IOPS reach its bandwidth: on a 200 IOPS, 100 MB/s drive, 16 concurrent readers went from 18-23 MiB/s to 78-85 MiB/s. A range read stops reading ahead where the range ends.
- `hangar backup create` writes manifest version `2`; `backup restore` still reads version `1`.
- Admin API bucket, access key, KMS key, bucket encryption and rewrap objects always carry their flags and counts, with `false`, `0` or `""` instead of leaving the field out, so `-o json` output has the same fields every time.
- Startup logs go through the structured logger, one line per listener, the data directory, the KMS backend and each generated secret's path.
- A sealed data key that does not open for its object (moved, context altered, record corrupted) answers `500 InternalError` instead of `403 AccessDenied`, and is logged as `object tampered` with the bucket, key, version id and KMS key id.

### Fixes

- `hangar backup restore` refuses a data directory that already holds `secrets` instead of removing the existing secrets when the copy fails.
- `hangar replication target add` no longer echoes the secret key typed at its terminal prompt.
- CLI flags placed after the arguments are applied: `hangar bucket delete photos --force` used to delete without `--force`, and `hangar bucket create assets --public` created a private bucket.
- `hangar scrub run` and `hangar backup` read the configuration like the server (defaults, file, environment) and never write a config file or create a database: a misspelled `-c` path used to write a default config and open an empty database. `backup` no longer fails on a file without `data_directory`.
- Object keys longer than 1024 bytes are refused with `400 KeyTooLongError` on PutObject, CopyObject, CreateMultipartUpload and browser POST uploads, as on AWS S3.
- Layout changes, node removal and drain, and anti-entropy and deep-scrub runs are recorded in the audit log.
- Release binaries and images report their version; the version stamp set at build time never reached the binary.
- GET and HEAD return the stored checksum only for whole-object reads with `x-amz-checksum-mode: ENABLED`. Ranged reads no longer carry the full-object checksum, which made AWS CLI and SDK multipart downloads fail checksum validation.
- Replication retries while a target is down no longer push back the heal pass: only rejections that will not change and heal-pass attempts against a target that answers count toward the per-change backoff, so after an outage the heal pass sends the changes the queue dropped within one `heal_interval` instead of up to a day later.
- A replication request whose remote target secret the KMS cannot open answers `503` with a generic message on the admin API and the S3 API, instead of `404` or `409` when the KMS key is missing or disabled. A missing master key for targets sealed before the KMS gets its own S3 error message.
- A replicated version or delete marker written to a Hangar target is acknowledged once stored, even if clearing the target's own pending version deletions for it fails afterwards; the failure is logged and the heal pass checks those deletions again.
- Bucket policy conditions on browser POST uploads read the encryption, ACL, storage class, Object Lock and tagging values from the signed form fields instead of headers only.
- An upload that was in progress when event notifications were turned on for its bucket now produces its event.
- CORS matches AWS S3: rejected preflights return S3 XML errors (`400 BadRequest`, `403 AccessForbidden`), `Access-Control-Allow-Credentials: true` is sent for non-wildcard origins, and `Vary` lists the CORS request headers.
- Browser POST uploads honour SSE-S3, SSE-C, `tagging` and Object Lock form fields, support `success_action_redirect`, and reject an `x-amz-date` whose date differs from the credential date.
- Deleting a bucket removes it from S3 key bucket lists, so a bucket created later with the same name does not inherit that access; a key left with no bucket works on none.
- Bucket access log records carry the object size.
- Turning on erasure coding in a cluster that holds replicated data no longer makes that data unreadable; anti-entropy converts it to shards over time.
- Dropping the previous cluster secret after a rotation no longer stops nodes from starting.
- `hangar cluster layout apply` sends the admin token, and `cluster anti-entropy run` and `deep-scrub run` no longer time out in the CLI after 30 seconds.
- `hangar bucket delete --force` deletes a non-empty bucket; it is refused on buckets with Object Lock.
- Suspending versioning on a bucket with Object Lock is refused with `409 InvalidBucketState`.
- Browser POST uploads apply the bucket default encryption.
- `UploadPartCopy` with a range past the end of the source returns `400 InvalidArgument`, as on AWS S3, instead of `500`.
- Write operations (CreateBucket, PutObject, UploadPart, bucket configuration PUTs) now return an empty body, so current AWS CLI and SDK versions no longer report a spurious 500.
- Listings hide keys and prefixes whose latest version is a delete marker.
- The server refuses to start with an invalid configuration or master key.
- The S3 and HTTP listeners resist slow clients, oversized bodies and handler panics.
- Shutdown drains in-flight requests and background jobs before closing storage.
- Background storage work, disk reservations and ingest waits are bounded, and free disk space is reserved so storage never runs out of space mid-write.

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
