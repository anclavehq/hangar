---
title: Configuration
description: Run Hangar with no config at all, override any key from the environment, and look up every key, its default and the rules the server checks at startup.
---

Hangar needs no configuration file. This page shows the defaults you get, the few keys most people change, how the environment overrides any key, where the generated secrets live, and every key with its default.

## No config needed

```sh
hangar server
```

With no file, the server starts with:

- the S3 API on `:9000`, all interfaces;
- the admin API on `127.0.0.1:8080`, loopback only;
- data in `./data`;
- an admin token and a master key generated on first start into `./data/secrets/`, see [Secrets](#secrets);
- lifecycle rules applied once a day, and garbage collection once a day.

A missing file is logged and never written. `-c` (default `config.toml`) points to an optional file.

## A typical file

Most installs change a handful of keys:

```toml
data_directory = "/var/lib/hangar"

[storage]
min_free_pct = 5

[s3]
region = "eu-west-3"
```

`hangar config init` writes a short commented file with these keys. Keys you leave out keep their default. The file is read once at startup: restart the server after you change it.

## Environment variables

Every key can be set from the environment with `HANGAR_<SECTION>_<KEY>` in upper case. Nested sections join with `_`:

| Key | Variable |
|---|---|
| `data_directory` | `HANGAR_DATA_DIRECTORY` |
| `[api] bind_addr` | `HANGAR_API_BIND_ADDR` |
| `[s3] enabled` | `HANGAR_S3_ENABLED` |
| `[kms.vault] endpoint` | `HANGAR_KMS_VAULT_ENDPOINT` |
| `[cluster] seeds` | `HANGAR_CLUSTER_SEEDS` |

- An environment variable wins over the file. When it replaces a value set in the file, the server logs a warning naming both.
- Lists are comma-separated: `HANGAR_CLUSTER_SEEDS=10.0.0.2:7000,10.0.0.3:7000`.
- Booleans are `true` or `false`, durations are strings such as `90s`, `15m` or `24h`, integers are plain numbers. A value that does not parse stops the server with an error naming the variable and the key.
- An empty variable counts as unset.
- `[[notify.webhook]]` and `[[sts.oidc]]` entries can only be set in the file.
- `HANGAR_ADMIN_TOKEN` and `HANGAR_MASTER_KEY` are short names for `HANGAR_API_ADMIN_TOKEN` and `HANGAR_SECURITY_MASTER_KEY`. Set only one of each pair.
- A `HANGAR_*` variable that matches no key is ignored with a warning that suggests the closest name.

### Secrets from files

Each secret also accepts a `_FILE` variant holding the path of a file with the value, for Docker and Kubernetes secrets. Surrounding whitespace is trimmed.

| Secret | Variables |
|---|---|
| `[api] admin_token` | `HANGAR_ADMIN_TOKEN`, `HANGAR_ADMIN_TOKEN_FILE` |
| `[security] master_key` | `HANGAR_MASTER_KEY`, `HANGAR_MASTER_KEY_FILE` |
| `[cluster] shared_secret_b64` | `HANGAR_CLUSTER_SHARED_SECRET_B64`, `HANGAR_CLUSTER_SHARED_SECRET_B64_FILE` |

Setting both a variable and its `_FILE` variant is an error.

## Secrets

The admin token protects the admin API, and the master key protects the built-in KMS keys and the stored S3 key secrets. When neither the file nor the environment provides one, `hangar server` generates it on first start:

| Secret | Generated file | Format |
|---|---|---|
| Admin token | `<data_directory>/secrets/admin-token` | 64 hex characters |
| Master key | `<data_directory>/secrets/master-key` | Base64 of 32 bytes |

- The directory is created with mode `0700` and the files with `0600`. A secret file readable by other users is logged as a warning.
- The token is printed once to standard output, between a `=== Hangar admin token` line and an `=== end of admin token ===` line, on the start that generates it. The logs, on standard error, only ever show the file path.
- Later starts read the files and generate nothing.
- A value from the file or the environment always wins. A server that has a token configured generates none.
- No token is generated when `allow_unauthenticated_admin = true`.
- In cluster mode no master key is generated: every node needs the same one, see [Cluster setup](/docs/cluster/setup/).
- A master key is generated only for a new data directory. A store that already holds data never gets a new one, so a key that went missing from the environment is reported instead of replaced: provide the original key again.

A master key stored next to the data protects S3 key secrets against a leaked database, not against someone who can read the whole data directory. For real protection, move it out: copy the content of `secrets/master-key` into `HANGAR_MASTER_KEY` or a `HANGAR_MASTER_KEY_FILE` outside the data directory, then delete the file. Supply the same value on every start: objects and S3 keys sealed under one master key cannot be read with another.

The `hangar` CLI finds the token on its own when it runs next to the data: it reads `HANGAR_ADMIN_TOKEN`, then `HANGAR_ADMIN_TOKEN_FILE`, then, when `--server` is a loopback address, `secrets/admin-token` under `HANGAR_DATA_DIRECTORY` (default `data`).

## Check and inspect

```sh
hangar config check -c config.toml
hangar config show -c config.toml
```

`config check` validates the file and the environment the way the server would, without starting it or touching the data directory. It prints the problems and exits `1`, or exits `0`. `config show` prints the effective configuration with secrets redacted and, for each key, where its value came from: `default`, `file`, `env HANGAR_...`, or the secrets file. See [CLI](/docs/reference/cli/#config).

## Full reference

```toml
# Holds the metadata database, the stored data, generated secrets and, by default,
# the audit log. A relative path is resolved from the server's working directory.
data_directory = "data"

# Serves Go profiling endpoints on 127.0.0.1:6060 (loopback only).
pprof = false

[api]
# Admin API. Loopback only by default.
bind_addr = "127.0.0.1:8080"

# Bearer token for every /admin/* endpoint, at least 32 characters.
# Empty = read or generate <data_directory>/secrets/admin-token.
admin_token = ""

# Opens the admin API without a token when none is set.
# Refused unless bind_addr is a loopback address.
allow_unauthenticated_admin = false

# Reverse proxies whose X-Forwarded-For and X-Forwarded-Proto headers are
# trusted, on the admin API and the S3 API. CIDRs or addresses.
trusted_proxies = []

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

# Size of the pieces objects are split into, 1 KiB to 64 MiB. Leave the default.
chunk_size = 4194304

# Drives to erasure-code chunks across, one directory per disk. Empty keeps chunks
# in data_directory. See Multiple drives and erasure coding.
drives = []
# Parity shards per chunk, 1 to half the drives. 0 picks 1 for 2 or 3 drives,
# else a quarter of the drives but at least 2.
parity = 0
# Drives that hold a synchronous copy of the metadata store, 2 to the number of
# drives. 0 picks 3, or 2 with two drives.
metadata_copies = 0

[gc]
# Time between runs that reclaim space no object uses any more. At least 1m.
interval = "24h"

[scrub]
# Time between background integrity checks. "0s" disables the schedule.
interval           = "0s"
# Read throughput limit for the scrub, in bytes per second. 0 = unlimited.
rate_bytes_per_sec = 0

[rate_limit]
# Request limit on the admin API, per client IP address.
enabled = false
max     = 100     # requests allowed per window
window  = "1m"

[s3]
enabled   = true
bind_addr = ":9000"
region    = "us-east-1"
# Base domain for virtual-host addressing (<bucket>.<base>). Empty = path-style only.
virtual_host_base = ""

[security]
# Base64 of 32 bytes. Empty = read or generate <data_directory>/secrets/master-key.
master_key = ""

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
# Applies per-bucket lifecycle rules on a schedule. At least 1m.
enabled  = true
interval = "24h"

[notify]
# Parallel webhook requests per target.
concurrency = 4

# One block per webhook target. None by default.
[[notify.webhook]]
id          = "audit"
endpoint    = "https://hooks.example.com/hangar"
auth_token  = ""      # sent as Authorization: Bearer <token> when set
queue_limit = 100000  # 0 = 100000

[sts]
# Temporary credentials: AssumeRole and AssumeRoleWithWebIdentity on the S3 listener.
# Off: the endpoint answers 404 and no identity provider is contacted.
enabled = false

# One block per OpenID Connect provider whose users may sign in. None by default.
[[sts.oidc]]
name       = "keycloak"                                  # referenced by role trust entries
issuer     = "https://sso.example.com/realms/acme"       # https; must equal the token iss claim
audiences  = ["hangar"]                                  # accepted aud values, at least one
jwks_url   = ""                                          # empty = discovered from <issuer>/.well-known/openid-configuration
algorithms = ["RS256", "ES256", "EdDSA"]                 # default: all three

[replication]
# Parallel requests per replication target.
concurrency   = 4
queue_limit   = 1000000   # changes kept waiting per target; 0 = 1000000
heal_interval = "15m"     # how often unsent versions and deletions are looked for again
```

The `[cluster]` keys are described in [Cluster setup](/docs/cluster/setup/#cluster-keys).

### `[api]`

The admin API only manages the server; objects are served by the S3 API. `bind_addr` defaults to `127.0.0.1:8080`, so the admin API is unreachable from other hosts until you bind it to another address. The Docker image binds `0.0.0.0:8080` inside the container, see [Docker](/docs/deploy/docker/).

`admin_token` protects every `/admin/*` endpoint, which the `hangar` CLI uses to manage buckets and keys. It must be at least 32 characters, otherwise the server refuses to start. Clients send it as `Authorization: Bearer <token>`. `allow_unauthenticated_admin = true` opens the admin API to anyone who can reach `bind_addr` when no token is set; the server refuses to start with it unless `bind_addr` is a loopback address. See [Admin token and S3 keys](/docs/configure/access/).

`trusted_proxies` lists the reverse proxies, as CIDRs or single addresses, whose `X-Forwarded-For` and `X-Forwarded-Proto` headers Hangar reads on both APIs. It is empty by default, so these headers are ignored and the peer address is the client. See [TLS and reverse proxy](/docs/deploy/tls/#what-changes-behind-a-proxy).

### `[tls]`

See [TLS and reverse proxy](/docs/deploy/tls/).

### `[storage]`

The disk safeguards refuse uploads on both APIs once a write would cross a threshold. Even with all three at `0`, Hangar keeps a reserve of 5% of the filesystem, capped at 1 GiB, free for its metadata database. See [Disk safeguards](/docs/operate/disk-safeguards/).

`sync_writes = true` means an acknowledged write survives a power loss. With `false`, writes are acknowledged before they reach the disk: a crashed process loses nothing, but a power loss or kernel crash can lose writes from the last few seconds, and the [scrub](/docs/operate/scrub/) can then report missing or corrupted data. Turn it off only on a host with a UPS or for data you can recreate.

`drives` lists one directory per disk. Two or more erasure-code every chunk across them with `parity` parity shards, so the node keeps reading with `parity` drives lost and keeps writing with `parity - 1` lost; the drive count and the parity cannot change once the drives are formatted. A single entry only moves the chunks to `<drive>/chunks`. A drive cannot sit inside `data_directory` or contain it. `drives` cannot be combined with cluster mode. See [Multiple drives and erasure coding](/docs/operate/drives/).

`metadata_copies` sets how many drives of a drive set hold a copy of the metadata store, which also keeps the objects up to 128 KiB. Every write reaches all of them before it is acknowledged, so losing `metadata_copies - 1` of those drives loses nothing. It defaults to 3, or 2 with two drives, takes a value from 2 to the number of drives, and needs at least two `drives`. The copies go to the first drives by index. See [Metadata protection](/docs/operate/drives/#metadata-protection).

### `[rate_limit]`

The limit counts requests per client IP address over `window` and answers `429` past `max`. It covers the admin API only, not the S3 API. `/healthz` is never limited. Failed admin authentication has its own fixed limit, see [Rate limits](/docs/reference/http-api/#rate-limits). Behind a reverse proxy every client shares the proxy's address unless the proxy is listed in `[api] trusted_proxies`, see [TLS and reverse proxy](/docs/deploy/tls/#what-changes-behind-a-proxy).

### `[s3]`

The S3 API runs on its own listener. `region` is the region clients must sign requests for. Set `enabled = false` to run the admin API alone.

`enabled` defaults to `true` for a new data directory only. When the data directory already holds a database from an older release and neither the file nor `HANGAR_S3_ENABLED` sets `enabled`, the S3 API stays off and the server logs a warning at startup; set `enabled = true` or `HANGAR_S3_ENABLED=true` to turn it on. `[lifecycle] enabled` follows the same rule, with `HANGAR_LIFECYCLE_ENABLED`. `hangar config show` lists these values with the source `default of a data directory created before this release`. For `virtual_host_base`, see [Virtual-host addressing](/docs/s3/virtual-host/).

### `[security]`

The master key protects the keys of the built-in KMS backend and the S3 key secrets Hangar stores. With the built-in backend and no master key (only possible in cluster mode, where none is generated), an upload that asks for SSE-S3 or SSE-KMS gets `503` and S3 key secrets are stored unencrypted. SSE-C does not need it, and neither do the Vault and KES backends. [Replication](/docs/s3/replication/) target secret keys are sealed through the KMS backend, so they need the master key only with the built-in backend. See [Encryption key rotation](/docs/operate/key-rotation/) and [Encryption](/docs/s3/encryption/).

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

Vault credentials never go in the file: they come from the named environment variables, and the KES identity from the key file.

### `[notify]`

Webhook targets for [event notifications](/docs/s3/event-notifications/). A bucket refers to a target by its `id` in the queue ARN `arn:hangar:sqs::<id>:webhook`.

| Key | Default | Meaning |
|---|---|---|
| `concurrency` | `4` | Webhook requests in flight per target, 1 to 256. |
| `webhook.id` | none, required | Target name: 1 to 64 letters, digits, `-` or `_`, unique. |
| `webhook.endpoint` | none, required | `http` or `https` URL that receives the `POST` requests. |
| `webhook.auth_token` | empty | Sent as `Authorization: Bearer <token>`. Empty sends no header. |
| `webhook.queue_limit` | `100000` | Events kept waiting for the target. Past it, the oldest are dropped. `0` uses the default. |

### `[sts]`

Enables temporary credentials, see [Temporary credentials and OIDC sign-in](/docs/operate/sts/). Roles, their policies and their trust are not configuration: they are managed with `hangar iam role`. The identity providers are, so that only the operator of the server decides which issuers to believe.

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | Serves `AssumeRole` and `AssumeRoleWithWebIdentity` on the S3 listener (`POST /`). When `false` the endpoint answers `404`, no provider is contacted and no background work runs. Also `HANGAR_STS_ENABLED`. Needs `[security] master_key`: the server refuses to start without it. |
| `oidc.name` | none, required | Provider name: 1 to 64 letters, digits, `-` or `_`, unique. Role trust entries refer to it. |
| `oidc.issuer` | none, required | `https` URL of the issuer, exactly as it appears in the `iss` claim of its tokens. `http` is accepted for a loopback host only. |
| `oidc.audiences` | none, at least one | Values of the `aud` claim that are accepted, a TOML array of strings. |
| `oidc.jwks_url` | discovered | `https` URL of the signing keys. Empty reads `jwks_uri` from `<issuer>/.well-known/openid-configuration`, whose `issuer` must equal the configured one. A discovered `jwks_uri` must be on the same scheme and host as the issuer, so set this for providers whose keys live on another host. |
| `oidc.algorithms` | `RS256`, `ES256`, `EdDSA` | Signature algorithms accepted for this provider. `none` and HMAC algorithms are never accepted. |

Every STS call is limited per client IP address, whatever headers it carries: at `[rate_limit] max` requests per `window` (100 per minute by default, whether or not `[rate_limit] enabled` is set) and, separately, at 10 failed requests per `window`. Behind a reverse proxy, list the proxy in `[api] trusted_proxies`, or every client shares its address.

### `[replication]`

Settings for [bucket replication](/docs/s3/replication/). Targets and rules are set per bucket through the API, not in this file.

| Key | Default | Meaning |
|---|---|---|
| `concurrency` | `4` | Requests in flight per replication target, 1 to 256. |
| `queue_limit` | `1000000` | Changes kept waiting per target. Past it, the oldest are dropped from the queue; their versions stay `PENDING`, their version deletions stay pending, and the heal pass sends them. `0` uses the default. |
| `heal_interval` | `"15m"` | How often each replicated bucket is scanned for versions still `PENDING` or `FAILED` and version deletions not acknowledged, 1 minute to 24 hours. |

### `[gc]`, `[metrics]`, `[audit]`, `[lifecycle]`, `[scrub]`

Garbage collection reclaims the space of data no object uses any more, every `interval`. For the others see [Metrics](/docs/operate/metrics/), [Audit log](/docs/operate/audit/), [Lifecycle](/docs/s3/lifecycle/) and [Scrub](/docs/operate/scrub/).

### Removed names

These names were renamed in 0.16 and are no longer read since v0.17. The server refuses a file that still sets one, with an error naming the replacement.

| Removed | Use |
|---|---|
| `[garbage_collection] interval_hours = 24` | `[gc] interval = "24h"` |
| `[scrub] interval_hours = 168` | `[scrub] interval = "168h"` |
| `[lifecycle] interval_hours = 24` | `[lifecycle] interval = "24h"` |
| `[rate_limit] window_sec = 60` | `[rate_limit] window = "1m"` |
| `[security] master_key_b64` | `[security] master_key` |
| `[cluster] listen` | `[cluster] bind_addr` |
| `[cluster] heartbeat_ms = 500` | `[cluster] heartbeat = "500ms"` |

## Validation

The server checks the file and the environment before it opens the database or writes anything. Any of these stops it with an error naming the key:

- A key the server does not know. The error suggests the closest valid key, as in `unknown key "api.bind_adr" (did you mean "api.bind_addr"?)`.
- A value of the wrong type, such as a number where a string is expected, or a bare number for a duration (`interval = 24` instead of `"24h"`).
- `data_directory` or `api.bind_addr` empty.
- `api.bind_addr`, `s3.bind_addr` (when S3 is enabled), `metrics.bind_addr` (when metrics are enabled) or `cluster.bind_addr` (when the cluster is enabled) not in `host:port` form, or with a port outside 0 to 65535. The host may be empty, as in `":9000"`.
- An admin token shorter than 32 characters.
- `storage.chunk_size` outside 1 KiB to 64 MiB, or `storage.min_free_pct` above 100.
- `gc.interval` below 1 minute, `scrub.interval` between 0 and 1 minute, or `lifecycle.interval` below 1 minute while lifecycle is enabled.
- A negative value in any size, count or rate key.
- `rate_limit.max` below 1 or `rate_limit.window` below 1 second while `rate_limit.enabled = true`.
- Only one of `tls.cert_file` and `tls.key_file` set, or a file that does not exist.
- A master key that is not base64 or does not decode to 32 bytes.
- `kms.backend` other than `local`, `vault` or `kes`, or an empty `kms.default_key`. With `vault`: an endpoint that is not an `http` or `https` URL, an empty `mount`, an `auth` other than `token` or `approle`, or an empty environment variable for the chosen auth. With `kes`: an endpoint that is not an `https` URL, or a missing `cert_file` or `key_file`. With either, a certificate or CA file that cannot be read.
- `replication.concurrency` outside 1 to 256, a negative `replication.queue_limit`, or a `replication.heal_interval` that is not a duration or is outside 1 minute to 24 hours.
- `notify.concurrency` outside 1 to 256, a `[[notify.webhook]]` with a missing, malformed or duplicate `id`, an `endpoint` that is not an `http` or `https` URL with a host, or a negative `queue_limit`.
- With the cluster enabled: no `bind_addr`, a missing or malformed `shared_secret_b64`, only one of `ec_data_shards` and `ec_parity_shards` set, a `heartbeat` below 10 ms, a `log_retention` below 1 second, or a `resync_wait` set below 1 second.
- A `data_directory` that holds no database while its `data/` subdirectory does, the layout older Docker setups used. Set `data_directory` to that subdirectory.

A rejected configuration creates nothing in the data directory.

## Health check

`GET /healthz` on the admin API port answers `200 {"status":"ok"}` without authentication or rate limiting. Point load balancer probes and uptime monitors at it.

`hangar healthcheck -c config.toml` calls that endpoint and exits `0` on `200`, `1` otherwise, within 2 seconds. It reads `[api] bind_addr` and `[tls]` from the same file and environment as the server and switches to HTTPS when `[tls]` is set, without verifying the certificate. When the host part of `bind_addr` is empty or `0.0.0.0`, it calls `127.0.0.1`. The Docker image uses it as its `HEALTHCHECK`.

## Shutdown

On `SIGTERM` or `SIGINT` the server stops accepting connections, waits for in-flight requests and background jobs, then closes the audit log and the database. The whole sequence has 25 seconds, which fits the default 30-second grace period of Docker and Kubernetes. If work is still running after 25 seconds, the server logs an error and exits with status `1`; the next start recovers the database on its own. A second signal during shutdown exits at once.

## Memory

In a container with a memory limit (cgroup v1 or v2) and no `GOMEMLIMIT` variable, Hangar sets the Go soft memory limit to 75% of the container limit and logs both values. It also sets the Go garbage collector target to `50` unless `GOGC` is set. Set `GOMEMLIMIT` or `GOGC` yourself to override either.

The metadata store sizes its memory from that limit. Its write buffer takes 1/16 of the limit, from 4 MiB to 32 MiB, and its block cache 1%, from 8 MiB to 64 MiB; with no limit, both take their maximum. Each [metadata copy](/docs/operate/drives/#metadata-protection) has its own write buffer and block cache, and under a limit the 1/16 share is split between the copies. A copy holds up to two write buffers at once while the older one is written to disk.

## Connection timeouts

The admin API and the S3 API apply fixed timeouts to every connection:

| Timeout | Value | What it bounds |
|---|---|---|
| Request head | 30 s | Time to receive the request line and headers, from the connection opening or from the first byte of the next keep-alive request. |
| Transfer progress | 60 s | Longest pause while reading a request body or writing a response. The timer restarts whenever data moves, so large and slow transfers keep going. |
| Keep-alive idle | 3 min | Time an idle keep-alive connection waits for its next request. |

On the S3 API, a client that stalls an upload past the progress timeout gets `400 RequestTimeout`. Request heads, including headers and SigV4 signatures, can be up to 16 KiB.

## Limits

- The file and the environment are read once. Changing a key, the admin token or the TLS certificate needs a restart.
- Connection timeouts are fixed and cannot be configured.
- The rate limit has one setting for all clients and counts per IP address. There is no per-token or per-bucket limit.
- `pprof` always binds to `127.0.0.1:6060`.

## Next

Create credentials for your applications: [Admin token and S3 keys](/docs/configure/access/).
