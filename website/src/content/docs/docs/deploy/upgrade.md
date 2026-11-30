---
title: Upgrading to 0.16
description: Move a Hangar 0.15 server to 0.16, step by step - configuration, Docker image, admin API, CLI and new defaults.
---

This page takes a server running 0.15 to 0.16. Version 0.16 reworks the CLI, the configuration and the admin API, and removes the native data plane and bucket tokens, so most sections below ask you to change something. Work through them in order: prepare with the old version still running, check the new binary against your configuration, then switch. The full list of changes is in the [changelog](/docs/project/changelog/#v0160-2026-11-30).

Deprecated command and configuration names still work in 0.16, with a warning, and are removed in v0.17. Move to the new names during this upgrade so that the next one needs no change.

## Before you upgrade

### List what the old version uses

With the 0.15 server still running, write down what the new version removes or changes:

```sh
hangar s3keys list
hangar bucket list
hangar tokens list <bucket>
```

- Every bucket token from `hangar tokens list`, with its bucket and permissions. 0.16 deletes them at the first start and you replace each with an S3 key, see [Bucket tokens](#native-data-plane-and-bucket-tokens).
- Every script or application that reads or writes objects on port `8080` (`PUT`, `GET`, `HEAD`, `DELETE` on `/<bucket>/<key>`, or `GET /<bucket>` listings). Those routes answer `404` in 0.16.
- Every script that calls the `hangar` CLI or the admin API and parses its output or its status codes.
- Your `config.toml` and the `HANGAR_*` variables you set.

### Back up the data directory

Stop the server and take a backup with the 0.15 binary, which still uses `-o` for the destination:

```sh
hangar backup create -c config.toml -o /backups/before-0.16
```

With Docker, run the old image as a one-off container, with a backup directory owned by user `10001`:

```sh
docker compose stop hangar
docker run --rm \
  -v /srv/hangar/data:/data \
  -v /srv/hangar/backups:/backups \
  ghcr.io/sowahq/hangar:0.15.0 \
  backup create -c /data/config.toml -o /backups/before-0.16
```

0.16 reads this backup too: `hangar backup restore` accepts manifest version `1`. To go back to 0.15, restore it with the 0.15 binary into an empty data directory. See [Backup and restore](/docs/operate/backup-restore/).

### Check the configuration with the new binary

Run `hangar config check` from the 0.16 binary, with the same file, environment and data directory as the server:

```sh
hangar config check -c config.toml
```

With Docker:

```sh
docker run --rm -v /srv/hangar/data:/data ghcr.io/anclavehq/hangar:0.16.0 config check -c /data/config.toml
```

It validates the file and the `HANGAR_*` variables without starting the server or writing anything. It stops on the errors the server would stop on (unknown key, admin token too short, old Docker data layout) and prints a warning for every deprecated key and for each default that changed. Fix what it reports, then run it again until it reports the file as valid. `hangar config show` prints the effective configuration, secrets redacted, with the source of every value.

## Configuration

### Renamed keys

Durations are now strings with a unit, such as `"90s"`, `"15m"` or `"24h"`, and every key that held a number of hours, seconds or milliseconds is renamed:

| 0.15 | 0.16 |
|---|---|
| `[garbage_collection] interval_hours = 24` | `[gc] interval = "24h"` |
| `[scrub] interval_hours = 168` | `[scrub] interval = "168h"` |
| `[lifecycle] interval_hours = 24` | `[lifecycle] interval = "24h"` |
| `[rate_limit] window_sec = 60` | `[rate_limit] window = "1m"` |
| `[security] master_key_b64` | `[security] master_key` |
| `[cluster] listen` | `[cluster] bind_addr` |
| `[cluster] heartbeat_ms = 500` | `[cluster] heartbeat = "500ms"` |

The old names still load, with a warning at every start, until v0.17. Setting an old name and its new name together is an error. An old name set to `0` keeps its 0.15 meaning: `[lifecycle] interval_hours = 0` runs the scheduler every 24 hours and `[scrub] interval_hours = 0` leaves the scheduled scrub off. The new duration keys refuse a bare number, and so do their variables: `HANGAR_GC_INTERVAL=24h`, not `24`.

No key was removed. The full list is in [Configuration](/docs/configure/configuration/#full-reference).

### Unknown keys stop the server

0.15 ignored keys it did not know. 0.16 refuses to start and names each unknown key with the closest valid one, for example `unknown key "s3.bind" (did you mean "s3.bind_addr"?)`. `hangar config check` reports the same errors: fix or remove each key.

### No config file is written

0.15 wrote a full `config.toml` on its first start. 0.16 never writes one: without a file it runs with the defaults and the `HANGAR_*` variables, and says so in its startup log. Every key can be set as `HANGAR_<SECTION>_<KEY>`, and secrets also from a file with a `_FILE` variant (`HANGAR_ADMIN_TOKEN_FILE`, `HANGAR_MASTER_KEY_FILE`).

A file written by 0.15 keeps working. It lists every key with the 0.15 defaults, including the deprecated names above and `enabled = false` under `[s3]` and `[lifecycle]`, so after this upgrade either edit it to the new names, or replace it with only the keys you changed. `hangar config init` writes a short commented file with the new defaults.

### Generated secrets

When no admin token is configured, 0.16 generates one at its first start into `<data_directory>/secrets/admin-token` (directory `0700`, file `0600`) and prints it once in the log. The admin API then works with that token. In 0.15 it denied every request until you set one.

No master key is generated for a data directory that already holds a database: a 0.15 server without a master key keeps running without one, and one with `master_key_b64` keeps its key. A configured token or key always wins and nothing is generated. See [Secrets](/docs/configure/configuration/#secrets).

## Docker image

The image changes name and moves from Alpine to `scratch`, and it sets two variables:

| 0.15 | 0.16 |
|---|---|
| `ghcr.io/sowahq/hangar` | `ghcr.io/anclavehq/hangar`: the project moved to the `anclavehq` organization. Earlier releases stay under the old name. |
| Data in `/data/data` (`data_directory = "data"` under `WORKDIR /data`) | `HANGAR_DATA_DIRECTORY=/data`: data in `/data` |
| Admin API on `:8080` | `HANGAR_API_BIND_ADDR=0.0.0.0:8080` inside the container |
| Exposes `8080` | Exposes `8080` and `9000` |
| `docker exec hangar sh` works | No shell: run `docker exec hangar hangar <command>` |

A volume laid out the 0.15 way makes 0.16 refuse to start, with an error that names `/data/data`, instead of opening an empty store. Pick one:

- Keep the layout: add `HANGAR_DATA_DIRECTORY: /data/data` to the container environment. The variable wins over `data_directory` in the file, so set it with `-e` or in the Compose file.
- Move the data: with the container stopped, move the contents of `/srv/hangar/data/data` up one level into `/srv/hangar/data`, next to `config.toml`, and remove the empty `data` directory.

Publish the admin API on the host loopback only, and add the S3 port, which 0.16 serves by default on new data directories and which you may turn on below:

```yaml
    ports:
      - "127.0.0.1:8080:8080"
      - "9000:9000"
```

The user is still `10001`, so the volume permissions do not change. See [Deploy with Docker](/docs/deploy/docker/).

## Admin API and security

### Bind address and token

| 0.15 | 0.16 | What to do |
|---|---|---|
| `[api] bind_addr = ":8080"` by default | `127.0.0.1:8080` by default | To reach the admin API from another host, set `bind_addr = "0.0.0.0:8080"` or a private address, and keep a token. The Docker image already binds `0.0.0.0:8080` inside the container. |
| Any admin token length | At least 32 characters, or the server refuses to start | Generate one with `openssl rand -hex 32`, and update `[api] admin_token` or `HANGAR_ADMIN_TOKEN` and your CLI environment. |
| `allow_unauthenticated_admin = true` on any address | Refused unless `[api] bind_addr` is a loopback address | Bind the admin API to `127.0.0.1`, or set a token. |
| `/status` read the token with or without `Bearer` | `Authorization: Bearer <token>` only, on every route | Add the `Bearer` scheme to health checks that send the token. |
| No throttling of wrong tokens | After 10 wrong tokens within a minute, the client IP gets `429` until the minute ends | Nothing; the right token is always accepted. |

### Status codes

Admin API errors now answer the status that matches the error, and carry a stable `code` next to the message, such as `{"error": "bucket not found: photos", "code": "BucketNotFound"}`. Scripts that matched `400` must match the new codes:

| Case | 0.15 | 0.16 |
|---|---|---|
| Missing bucket, key or configuration | `400` on several routes | `404` |
| Bucket that exists or is not empty, other state conflicts | `400` | `409` |
| Validation failure | `400` | `400` |
| Internal failure | `400` with the raw error | `500` with `Internal server error` |

`POST /admin/lifecycle/run` now starts the pass in the background and answers `202`, instead of waiting for the statistics. Read the result with `GET /admin/lifecycle/run`; its fields are snake case (`objects_expired`, not `ObjectsExpired`). See [Errors](/docs/reference/http-api/#errors) for the code list.

### `/status`

Without the admin token, `GET /status` answers only `{"status":"ok","version":"..."}`, or `503` with `{"status":"degraded","version":"..."}` when a health check fails. Send the token as `Authorization: Bearer` to get the full report. For a liveness probe that needs no token, use `GET /healthz`.

### Native data plane and bucket tokens

0.16 serves objects through the S3 API only. On the admin port, `GET /<bucket>` and `GET`, `HEAD`, `PUT`, `POST` and `DELETE` on `/<bucket>/<key>` answer `404`. Bucket tokens go with them: `hangar tokens` and `/admin/buckets/:bucket/tokens` are removed, and the tokens stored by 0.15 are deleted at the first start, which logs how many it removed.

For each token you listed before the upgrade, create an S3 key restricted to the same bucket and the same permissions:

```sh
hangar access-key create -p read,write -b photos
```

Then point the application at the S3 API (`:9000` by default) with that key, through any S3 SDK, `aws s3` or `rclone`:

```sh
aws --endpoint-url http://127.0.0.1:9000 s3 cp report.pdf s3://photos/report.pdf
```

The S3 API must be on: see [S3 API and lifecycle defaults](#s3-api-and-lifecycle-defaults). See [Access](/docs/configure/access/#replacing-bucket-tokens).

## CLI

### Renamed commands

The CLI is rebuilt as noun then verb. Commands marked deprecated still run until v0.17, hidden from `--help`, with a notice on stderr. The others fail with a usage error.

| 0.15 | 0.16 | Old form |
|---|---|---|
| `hangar s3keys create\|list\|update\|delete` | `hangar access-key create\|list\|update\|delete`, plus `get` | Deprecated |
| `hangar tokens create\|list\|delete` | `hangar access-key create -p <perm> -b <bucket>` | Removed |
| `hangar sse list` | `hangar kms key get hangar-default`, or the id in `[kms] default_key` | Deprecated |
| `hangar sse rotate` | `hangar kms key rotate hangar-default`, or the id in `[kms] default_key` | Deprecated |
| `hangar sse activate` | None: the KMS default key is the active key | Removed |
| `hangar bucket versioning <bucket> --status enabled\|suspended` | `hangar bucket versioning enable\|suspend <bucket>`, plus `get` | Removed |
| `hangar bucket public <bucket> [--off]` | `hangar bucket public set <bucket> --enabled=true\|false`, plus `get` | Removed |
| `hangar bucket quota <bucket> --max-bytes N --max-objects N` | `hangar bucket quota set <bucket> --max-bytes N --max-objects N`, plus `get` and `delete` | Removed |
| `hangar bucket lifecycle run` | `hangar lifecycle run start`, then `hangar lifecycle run status` | Deprecated |
| `hangar bucket object-lock enable <bucket>` | `hangar bucket object-lock set <bucket>` | Deprecated |
| `hangar backup create -o <dir>` | `hangar backup create <dir>` | Removed |
| `hangar backup restore -i <dir>` | `hangar backup restore <dir>` | Removed |
| `hangar cluster init -o <file>` | `hangar cluster init --out <file>` | Removed: `-o` is now `--output` |
| `hangar cluster init --listen <addr>` | `hangar cluster init --bind-addr <addr>` | Deprecated |
| `hangar cluster layout show` | `hangar cluster layout get` | Deprecated |
| `hangar cluster layout apply <file>` | `hangar cluster layout apply -f <file>` | Removed |

Two behaviours change under the new names: `bucket quota set` keeps a limit you do not pass, and `access-key update` changes only what you pass (`--perm` alone keeps the bucket scope, `--bucket` alone keeps the permissions, `--all-buckets` lifts the scope). The deprecated `s3keys update` keeps its 0.15 meaning, where leaving out `--bucket` gives the key every bucket.

If you ran a pre-release build of 0.16, these names are deprecated too: `hangar kms create|list|show|rotate|enable|disable` (now `hangar kms key ...`, with `get` for `show`), a bare `hangar kms rewrap` (now `kms rewrap start`), `hangar bucket remote add|list|remove` (now `hangar replication target add|list|delete`) and `hangar bucket replication set|get|delete|resync|status` (now `hangar replication rule set|get|delete` and `hangar replication resync|status`).

Every command is listed in the [CLI reference](/docs/reference/cli/).

### Scripts

| 0.15 | 0.16 | What to do |
|---|---|---|
| A label followed by JSON | A table or a key/value block | Add `-o json` or set `HANGAR_OUTPUT=json`. It prints one JSON document on stdout: an array for a list, the API object otherwise, `{"deleted": "<id>"}` for a delete. |
| Every failure exits `1` | `1` error, `2` usage, `3` not found, `4` conflict, `5` authentication or permission, `6` server unavailable | Match the code you handle. Errors go to stderr as `error: <message>`, or `{"error": {...}}` with `-o json`. |
| Deletes run without asking | Deletes, `kms key disable`, `cluster node remove`, `storage drive replace` and `backup restore` ask on a terminal, and without one refuse with exit code `2` | Add `--yes` (`-y`) to scripts and one-off containers. |
| `--file` on some document commands, a path on others | `-f <file>`, or `-f -` for stdin, on `bucket policy set`, `bucket cors set`, `bucket lifecycle set`, `replication rule set` and `cluster layout apply` | Pass documents with `-f`. |
| Default server `http://localhost:8080` | `http://127.0.0.1:8080` | Set `--server` or `HANGAR_SERVER` if the admin API is elsewhere. |

On the server host, the CLI finds the generated token by itself for a loopback server: it reads `HANGAR_ADMIN_TOKEN`, then `HANGAR_ADMIN_TOKEN_FILE`, then `secrets/admin-token` under `HANGAR_DATA_DIRECTORY` (default `data`).

## S3 API and lifecycle defaults

The S3 API and the lifecycle scheduler are now on by default, but only for a new data directory. An upgraded server keeps them as they were:

| Setting | New data directory | Data directory from 0.15 |
|---|---|---|
| `[s3] enabled` | `true`: the S3 API listens on `:9000` | Off unless set, with a warning at every start |
| `[lifecycle] enabled` | `true`: bucket lifecycle rules apply once a day | Off unless set, with a warning at every start |

To turn either on, set `enabled = true` in its section, or `HANGAR_S3_ENABLED=true` and `HANGAR_LIFECYCLE_ENABLED=true`. A `config.toml` written by 0.15 sets `enabled = false` in both sections explicitly, so change those lines to `true`. To keep a feature off and silence the warning, set `enabled = false`. You need the S3 API to replace the native data plane and bucket tokens.

## Drive sets

0.16 can spread one node's chunks over several local drives with erasure coding, and mirror the metadata store on them. An upgraded server keeps its single `data_directory` until you list drives in `[storage] drives`. If you do, the existing store is copied onto the drives at the first start and kept as `store.migrated-<date>`, and the chunks move onto the drives in the background. Do it as its own step after the upgrade, with a fresh backup: see [Move an existing node onto drives](/docs/operate/drives/#move-an-existing-node-onto-drives).

## After you upgrade

Start the server and check it:

```sh
hangar status
hangar bucket list
```

`hangar status` sends the token and prints the full health report. On a node with drives, also run:

```sh
hangar storage status
```

Then read the startup log:

- Each deprecated key logs `<old> is deprecated and will be removed in the next release: use <new>`. Rename it before v0.17.
- A deprecated command prints `'<command>' is deprecated and will be removed in the next release: use '<replacement>'` on stderr. Update the script that ran it.
- `the S3 API stays off` or `the lifecycle scheduler stays off` means the setting still has its 0.15 default; set it explicitly, as above.
- A line about deleted legacy bucket tokens confirms they are gone; check that each application now uses its S3 key.
- A generated admin token is printed once: store it, or set your own.
