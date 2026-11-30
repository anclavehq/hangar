---
title: Configuration
description: Every config.toml key of the Hangar server, its default, and the rules the server checks at startup.
---

This page lists every key of `config.toml` with its default value, the environment variables that override it, and what makes the server refuse to start.

## The file

The server reads one TOML file, given with `-c` (`config.toml` in the working directory by default):

```sh
hangar server -c /etc/hangar/config.toml
```

- If the file does not exist, the server writes one with every default and starts with it.
- Keys you leave out keep their default, so a file can hold only the keys you change.
- A file that cannot be parsed or fails validation stops the server with an error naming the key. The file is left untouched.
- The file is read once at startup. Restart the server after you change it.

Two environment variables override the file:

| Variable | Overrides | Format |
|---|---|---|
| `HANGAR_ADMIN_TOKEN` | `[api] admin_token` | At least 32 characters. `openssl rand -hex 32` gives a good one. |
| `HANGAR_MASTER_KEY` | `[security] master_key_b64` | Base64 of exactly 32 bytes: `openssl rand -base64 32`. |

When the variable is set and not empty, it wins over the file.

## Full reference

```toml
# Holds the metadata database, the stored data and, by default, the audit log.
# A relative path is resolved from the server's working directory.
data_directory = "data"

# Serves Go profiling endpoints on 127.0.0.1:6060 (loopback only).
pprof = false

[api]
# Admin API. Loopback only by default.
bind_addr = "127.0.0.1:8080"

# Bearer token for every /admin/* endpoint. Empty disables the admin API.
admin_token = ""

# Opens the admin API without a token when admin_token is empty.
# Refused unless bind_addr is a loopback address.
allow_unauthenticated_admin = false

[tls]
# Serve the admin API and the S3 API over TLS. Set both or neither.
cert_file = ""
key_file  = ""

[storage]
# Compress new data. Changing it never affects data already written.
enable_compression = true

# Disk safeguards. 0 disables each one.
min_free_bytes = 0   # free bytes to keep on the data filesystem
min_free_pct   = 0   # free percentage to keep on the data filesystem
node_max_bytes = 0   # cap on the size of the data directory

# Flush every write to disk before acknowledging it.
sync_writes = true

[garbage_collection]
# Hours between runs that reclaim space no object uses any more.
interval_hours = 24

[scrub]
# Hours between background integrity checks. 0 disables the schedule.
interval_hours     = 0
# Read throughput limit for the scrub, in bytes per second. 0 = unlimited.
rate_bytes_per_sec = 0

[rate_limit]
# Request limit on the admin API, per client IP address.
enabled    = false
max        = 100   # requests allowed per window
window_sec = 60

[s3]
enabled   = false
bind_addr = ":9000"
region    = "us-east-1"
# Base domain for virtual-host addressing (<bucket>.<base>). Empty = path-style only.
virtual_host_base = ""

[security]
# Master key for the built-in KMS, base64 of 32 bytes. Empty disables SSE-S3 and
# SSE-KMS with the local backend.
master_key_b64 = ""

[kms]
# Where SSE-S3 and SSE-KMS keys live: "local", "vault" or "kes".
backend     = "local"
# Key used by SSE-S3, and by SSE-KMS when a request names no key.
default_key = "hangar-default"

[kms.vault]
endpoint      = ""             # https://vault.internal:8200
mount         = "transit"
namespace     = ""
auth          = "token"        # "token" or "approle"
token_env     = "VAULT_TOKEN"  # variable holding the token
approle_mount = "approle"
role_id_env   = "VAULT_ROLE_ID"
secret_id_env = "VAULT_SECRET_ID"
ca_file       = ""

[kms.kes]
endpoint  = ""                 # https://kes.internal:7373
cert_file = ""                 # client certificate, required
key_file  = ""                 # client private key, required
ca_file   = ""

[metrics]
# Prometheus endpoint on its own listener.
enabled   = false
bind_addr = "127.0.0.1:9100"

[audit]
# JSON Lines audit log with size and age rotation.
enabled        = false
path           = ""    # empty = <data_directory>/audit.log
max_size_mb    = 100
max_backups    = 5
retention_days = 30

[lifecycle]
# Applies per-bucket lifecycle rules on a schedule.
enabled        = false
interval_hours = 24

[notify]
# Parallel webhook requests per target.
concurrency = 4

# One block per webhook target. None by default.
[[notify.webhook]]
id          = "audit"
endpoint    = "https://hooks.example.com/hangar"
auth_token  = ""      # sent as Authorization: Bearer <token> when set
queue_limit = 100000  # 0 = 100000

[replication]
# Parallel requests per replication target.
concurrency = 4
queue_limit = 1000000   # changes kept waiting per target; 0 = 1000000
heal_interval = "15m"   # how often unsent versions and deletions are looked for again
```

A file written by the server on first start also contains `[storage] chunk_size` and a `[cluster]` section. Leave `chunk_size` at its default. The cluster keys are described in [Cluster](/docs/cluster/overview/).

### `[api]`

The admin API only manages the server; objects are served by the S3 API. `bind_addr` defaults to `127.0.0.1:8080`, so the admin API is unreachable from other hosts until you bind it to another address. In a container, bind `0.0.0.0:8080` and publish the port on the host's loopback, see [Docker](/docs/deploy/docker/).

`admin_token` protects every `/admin/*` endpoint, which the `hangar` CLI uses to manage buckets and keys. It must be at least 32 characters, otherwise the server refuses to start. Clients send it as `Authorization: Bearer <token>`. With no token set, every `/admin/*` request gets `503` and the server logs at startup that the admin API is disabled. `allow_unauthenticated_admin = true` opens the admin API to anyone who can reach `bind_addr`; the server refuses to start with it unless `bind_addr` is a loopback address. See [Admin token and S3 keys](/docs/configure/access/).

### `[tls]`

See [TLS and reverse proxy](/docs/deploy/tls/).

### `[storage]`

The disk safeguards refuse uploads on both APIs once a write would cross a threshold. Even with all three at `0`, Hangar keeps a reserve of 5% of the filesystem, capped at 1 GiB, free for its metadata database. See [Disk safeguards](/docs/operate/disk-safeguards/).

`sync_writes = true` means an acknowledged write survives a power loss. With `false`, writes are acknowledged before they reach the disk: a crashed process loses nothing, but a power loss or kernel crash can lose writes from the last few seconds, and the [scrub](/docs/operate/scrub/) can then report missing or corrupted data. Turn it off only on a host with a UPS or for data you can recreate.

### `[rate_limit]`

The limit counts requests per client IP address over a window of `window_sec` seconds and answers `429` past `max`. It covers the admin API only, not the S3 API. `/healthz` is never limited. Failed admin authentication has its own fixed limit, see [Rate limits](/docs/reference/http-api/#rate-limits). Behind a reverse proxy every client shares the proxy's address, see [TLS and reverse proxy](/docs/deploy/tls/#what-changes-behind-a-proxy).

### `[s3]`

The S3 API runs on its own listener. `region` is the region clients must sign requests for. For `virtual_host_base`, see [Virtual-host addressing](/docs/s3/virtual-host/).

### `[security]`

The master key protects the keys of the built-in KMS backend. With that backend and no master key, an upload that asks for SSE-S3 or SSE-KMS gets `503`. SSE-C does not need it, and neither do the Vault and KES backends. When a master key is set, Hangar also encrypts the S3 key secrets it stores. [Replication](/docs/s3/replication/) target secret keys are sealed through the KMS backend, so they need the master key only with the built-in backend. See [Encryption key rotation](/docs/operate/key-rotation/) and [Encryption](/docs/s3/encryption/).

### `[kms]`

Selects the KMS that seals the per-object data keys of SSE-S3 and SSE-KMS. See [KMS backends and keys](/docs/operate/kms-keys/).

| Key | Default | Meaning |
|---|---|---|
| `backend` | `local` | `local`, `vault` or `kes`. |
| `default_key` | `hangar-default` | Key used by SSE-S3 and by SSE-KMS requests that name none. Created on first use. |
| `vault.endpoint` | empty | `http` or `https` URL of Vault. Required with `vault`. |
| `vault.mount` | `transit` | Path of the Transit engine. |
| `vault.namespace` | empty | Vault Enterprise namespace. |
| `vault.auth` | `token` | `token` or `approle`. |
| `vault.token_env` | `VAULT_TOKEN` | Environment variable holding the token, with `auth = "token"`. |
| `vault.approle_mount` | `approle` | AppRole auth mount, with `auth = "approle"`. |
| `vault.role_id_env` | `VAULT_ROLE_ID` | Environment variable holding the role id. |
| `vault.secret_id_env` | `VAULT_SECRET_ID` | Environment variable holding the secret id. |
| `vault.ca_file` | empty | PEM file of CAs trusted for Vault, added to the system ones. |
| `kes.endpoint` | empty | `https` URL of KES. Required with `kes`. |
| `kes.cert_file`, `kes.key_file` | empty | Client certificate and key KES authenticates Hangar with. Required with `kes`. |
| `kes.ca_file` | empty | PEM file of CAs trusted for KES, added to the system ones. |

Secrets never go in the file: Vault credentials come from the named environment variables and the KES identity from the key file.

### `[notify]`

Webhook targets for [event notifications](/docs/s3/event-notifications/). A bucket refers to a target by its `id` in the queue ARN `arn:hangar:sqs::<id>:webhook`.

| Key | Default | Meaning |
|---|---|---|
| `concurrency` | `4` | Webhook requests in flight per target, 1 to 256. |
| `webhook.id` | none, required | Target name: 1 to 64 letters, digits, `-` or `_`, unique. |
| `webhook.endpoint` | none, required | `http` or `https` URL that receives the `POST` requests. |
| `webhook.auth_token` | empty | Sent as `Authorization: Bearer <token>`. Empty sends no header. |
| `webhook.queue_limit` | `100000` | Events kept waiting for the target. Past it, the oldest are dropped. `0` uses the default. |

### `[replication]`

Settings for [bucket replication](/docs/s3/replication/). Targets and rules are set per bucket through the API, not in this file.

| Key | Default | Meaning |
|---|---|---|
| `concurrency` | `4` | Requests in flight per replication target, 1 to 256. |
| `queue_limit` | `1000000` | Changes kept waiting per target. Past it, the oldest are dropped from the queue; their versions stay `PENDING`, their version deletions stay pending, and the heal pass sends them. `0` uses the default. |
| `heal_interval` | `"15m"` | How often each replicated bucket is scanned for versions still `PENDING` or `FAILED` and version deletions not acknowledged, 1 minute to 24 hours. |

### `[metrics]`, `[audit]`, `[lifecycle]`, `[scrub]`

See [Metrics](/docs/operate/metrics/), [Audit log](/docs/operate/audit/), [Lifecycle](/docs/s3/lifecycle/) and [Scrub](/docs/operate/scrub/).

## Validation

The server checks the whole file before it opens the database. Any of these stops it with an error naming the key:

- `data_directory` or `api.bind_addr` empty.
- `api.bind_addr`, `s3.bind_addr` (when S3 is enabled), `metrics.bind_addr` (when metrics are enabled) or `cluster.listen` (when the cluster is enabled) not in `host:port` form, or with a port outside 0 to 65535. The host may be empty, as in `":9000"`.
- `storage.min_free_pct` above 100.
- `garbage_collection.interval_hours` below 1.
- A negative value in any size, count, interval or rate key.
- `rate_limit.max` or `rate_limit.window_sec` below 1 while `rate_limit.enabled = true`.
- Only one of `tls.cert_file` and `tls.key_file` set, or a file that does not exist.
- A master key that is not base64 or does not decode to 32 bytes.
- `kms.backend` other than `local`, `vault` or `kes`, or an empty `kms.default_key`. With `vault`: an endpoint that is not an `http` or `https` URL, an empty `mount`, an `auth` other than `token` or `approle`, or an empty environment variable for the chosen auth. With `kes`: an endpoint that is not an `https` URL, or a missing `cert_file` or `key_file`. With either, a certificate or CA file that cannot be read.
- `replication.concurrency` outside 1 to 256, a negative `replication.queue_limit`, or a `replication.heal_interval` that is not a duration or is outside 1 minute to 24 hours.
- `notify.concurrency` outside 1 to 256, a `[[notify.webhook]]` with a missing, malformed or duplicate `id`, an `endpoint` that is not an `http` or `https` URL with a host, or a negative `queue_limit`.
- With the cluster enabled: no `listen`, a missing or malformed `shared_secret_b64`, or only one of `ec_data_shards` and `ec_parity_shards` set.

A rejected file does not create the data directory's database.

## Health check

`GET /healthz` on the admin API port answers `200 {"status":"ok"}` without authentication or rate limiting. Point load balancer probes and uptime monitors at it.

`hangar healthcheck -c config.toml` calls that endpoint and exits `0` on `200`, `1` otherwise, within 2 seconds. It takes the port from `[api] bind_addr` and switches to HTTPS when `[tls]` is set, without verifying the certificate. When the host part of `bind_addr` is empty or `0.0.0.0`, it calls `127.0.0.1`. The Docker image uses it as its `HEALTHCHECK`.

## Shutdown

On `SIGTERM` or `SIGINT` the server stops accepting connections, waits for in-flight requests and background jobs, then closes the audit log and the database. The whole sequence has 25 seconds, which fits the default 30-second grace period of Docker and Kubernetes. If work is still running after 25 seconds, the server logs an error and exits with status `1`; the next start recovers the database on its own. A second signal during shutdown exits at once.

## Memory

In a container with a memory limit (cgroup v1 or v2) and no `GOMEMLIMIT` variable, Hangar sets the Go soft memory limit to 75% of the container limit and logs both values. It also sets the Go garbage collector target to `50` unless `GOGC` is set. Set `GOMEMLIMIT` or `GOGC` yourself to override either.

## Connection timeouts

The admin API and the S3 API apply fixed timeouts to every connection:

| Timeout | Value | What it bounds |
|---|---|---|
| Request head | 30 s | Time to receive the request line and headers, from the connection opening or from the first byte of the next keep-alive request. |
| Transfer progress | 60 s | Longest pause while reading a request body or writing a response. The timer restarts whenever data moves, so large and slow transfers keep going. |
| Keep-alive idle | 3 min | Time an idle keep-alive connection waits for its next request. |

On the S3 API, a client that stalls an upload past the progress timeout gets `400 RequestTimeout`. Request heads, including headers and SigV4 signatures, can be up to 16 KiB.

## Limits

- The file is read once. Changing a key, the admin token or the TLS certificate needs a restart.
- Connection timeouts are fixed and cannot be configured.
- The rate limit has one setting for all clients and counts per IP address. There is no per-token or per-bucket limit.
- `pprof` always binds to `127.0.0.1:6060`.

## Next

Create credentials for your applications: [Admin token and S3 keys](/docs/configure/access/).
