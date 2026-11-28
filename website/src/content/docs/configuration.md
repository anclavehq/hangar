---
title: Configuration
description: Full config.toml reference for Hangar.
---

Hangar is configured through a single `config.toml`. The path is passed via `-c`:

```sh
./bin/hangar server -c config.toml
```

If the file is missing, it is created with defaults on first start. A file that cannot be parsed makes the server refuse to start and is left untouched. Keys that are absent from a partial file keep their default values.

## Full reference

```toml
# Where chunks, Pebble DB, metadata, and (optionally) the audit log live.
data_directory = "data"

# Serves /debug/pprof on 127.0.0.1:6060 (loopback only).
pprof = false

[api]
# Native HTTP API listen address. Admin endpoints live here.
bind_addr = ":8080"

# Bearer token protecting every /admin/* endpoint.
# Empty = the admin API is disabled, unless allow_unauthenticated_admin = true.
# Override with the HANGAR_ADMIN_TOKEN env var (wins over this file).
admin_token = ""

[tls]
# Serve the native HTTP API and the S3 API over TLS with this certificate pair.
# Both must be set to enable TLS; leave empty to serve plain HTTP
# (e.g. behind a TLS-terminating reverse proxy). Metrics stay plain HTTP.
cert_file = ""
key_file  = ""

[storage]
# Target chunk size before compression / encryption.
chunk_size = 4194304        # 4 MiB

# zstd compression for new chunks. Each chunk records its own encoding,
# so changing this never affects data already written.
enable_compression = true

# Disk safeguards — refuse PUT once any of these would be violated.
# 0 = disabled.
min_free_bytes  = 0         # absolute minimum free bytes on the data filesystem
min_free_pct    = 0         # minimum free percentage of the data filesystem
node_max_bytes  = 0         # cap on bytes used by this node's data directory

# Default true (durable): each new chunk file is fsynced before it is renamed
# into place, the chunk directories are fsynced, and only then is the metadata
# written to Pebble with an fsync, so an acknowledged PUT survives power loss.
# Set false to skip all three fsyncs for throughput. A process crash (kill -9)
# still loses nothing, because written data stays in the OS page cache. A power
# loss or kernel crash can lose writes acknowledged in the last seconds, and can
# leave metadata pointing at chunk files that were not on disk yet (scrub
# reports them as missing or corrupted). Safe on a UPS-backed host or for
# non-critical data.
sync_writes = true

[garbage_collection]
# How often the GC sweeps chunks no object references (mark-and-sweep).
interval_hours = 24

[scrub]
# Background integrity scrub. interval_hours = 0 disables it.
# rate_bytes_per_sec throttles disk reads; 0 = unlimited.
interval_hours      = 0
rate_bytes_per_sec  = 0

[rate_limit]
# Per-token (or per-IP if anonymous) sliding window on the native HTTP API.
enabled    = false
max        = 100
window_sec = 60

[s3]
# Expose the S3-compatible API on a separate port.
enabled   = false
bind_addr = ":9000"
region    = "us-east-1"

# Optional virtual-host addressing. When set, requests with
# `Host: <bucket>.<virtual_host_base>` route as `/<bucket><path>`.
# Path-style continues to work in parallel. Leave empty to disable.
# See /operations/virtual-host/
virtual_host_base = ""

[security]
# Server master key for SSE-S3. Base64-encoded, must decode to 32 bytes.
# Empty disables SSE-S3 — PUT with `x-amz-server-side-encryption: AES256` returns 503.
# Override with the HANGAR_MASTER_KEY env var (wins over this file).
master_key_b64 = ""  # must be base64 of 32 bytes; an invalid value aborts startup

[metrics]
# Prometheus endpoint on its own port (so you can firewall it separately).
# Exposes hangar_* metrics plus the standard process/go collectors.
enabled   = false
bind_addr = ":9100"

[audit]
# JSONL audit log with size + age rotation.
# path defaults to <data_directory>/audit.log when empty.
enabled         = false
path            = ""
max_size_mb     = 100
max_backups     = 5
retention_days  = 30

[lifecycle]
# Scheduled lifecycle runner: expires objects and aborts stale multipart uploads
# according to the per-bucket lifecycle XML config.
enabled        = false
interval_hours = 24
```

## Validation

The server checks the whole file before it opens the database. Any of these makes it refuse to start, with an error naming the key:

- `storage.chunk_size` outside 1024 to 67108864 bytes (1 KiB to 64 MiB).
- `garbage_collection.interval_hours` below 1.
- `rate_limit.max` or `rate_limit.window_sec` below 1 while `rate_limit.enabled = true`.
- `api.bind_addr`, `s3.bind_addr` (when S3 is enabled), `metrics.bind_addr` (when metrics are enabled) or `cluster.listen` (when the cluster is enabled) not in `host:port` form, or with a port outside 0 to 65535. The host may be empty, as in `":9000"`.
- With the cluster enabled, only one of `ec_data_shards` and `ec_parity_shards` set, or both summing to more than 256.
- An invalid master key, an incomplete TLS pair or a malformed cluster secret.

A rejected file leaves no Pebble store behind and does not replace a configuration loaded earlier in the same process.

## Shutdown

On `SIGTERM` or `SIGINT` the server stops accepting connections, waits for in-flight requests and background jobs (GC, scrub, lifecycle, cluster loops) to finish, then closes the audit log and the Pebble store. The whole sequence has a 25-second budget, so it fits the default 30-second grace period of Docker and Kubernetes. If something is still running when the budget runs out, the server logs an error, exits with status 1 and leaves Pebble to recover from its write-ahead log on the next start. A second signal during shutdown exits immediately.

## Generating a master key

```sh
openssl rand -base64 32
```

Set it via `[security] master_key_b64` or `HANGAR_MASTER_KEY`. The env var wins if both are set. An invalid value (not base64, or not 32 bytes once decoded) aborts startup. SSE-C does not require the master key.

The first server boot with a master key configured seeds a default entry in the SSE keyring under id `default`. Rotate later with `POST /admin/sse/keys/rotate` — see [SSE key rotation](/operations/sse-key-rotation/).

## Disk safeguards

Every `PutObject` (native + S3) checks the data filesystem before accepting the body and returns a 507-style error if the request would push past a threshold. Without configuration the threshold is a built-in reserve of 5% of the filesystem, capped at 1 GiB, kept free so Pebble can always flush; `min_free_bytes` raises that floor, and `min_free_pct` and `node_max_bytes` add their own checks. Set them on production deployments — a full Pebble store can corrupt on the next write.

## Memory limit

When the server runs in a container with a memory limit (cgroup v2 `memory.max` or cgroup v1 `memory.limit_in_bytes`) and the `GOMEMLIMIT` environment variable is not set, Hangar sets the Go soft memory limit to 75% of the container limit at startup and logs both values. `GOMEMLIMIT` always wins when it is set, and nothing changes when no limit is found (`max`, or no cgroup files).

The effective soft limit also sizes two internal pools: the Pebble block cache gets 1% of it (between 8 MiB and 64 MiB, 64 MiB without a limit) and the in-flight chunk buffers of PUT and UploadPart requests get 3% of it, counted in `chunk_size` slots (between 2 and 64 slots, 256 MiB worth without a limit). A request waits for a free slot instead of allocating past that budget. Idle buffers and free heap are returned to the OS one second after the server goes idle.

Hangar also sets the Go garbage collector target (`GOGC`) to 50 at startup, because the Pebble block cache and memtables live on the Go heap and would otherwise double their footprint before each collection. A `GOGC` environment variable always wins.

## Connection timeouts

The native HTTP API and the S3 API apply fixed timeouts to every connection. They are not configurable.

| Timeout | Value | What it bounds |
|---|---|---|
| Request head | 30 s | Time from the connection opening, or from the first byte of the next keep-alive request, until the request line, headers and the first 8 KiB of body have arrived. |
| Transfer progress | 60 s | Longest pause allowed in the middle of reading a request body or writing a response. The timer restarts on every read and on every 64 KiB written, so uploads and downloads of any size and duration keep going as long as data moves. |
| Keep-alive idle | 3 min | Time an idle keep-alive connection waits for its next request. |

A client that stalls an upload past the progress timeout gets `400 RequestTimeout` on the S3 API and the connection is closed. Request heads, including headers and SigV4 signatures, can be up to 16 KiB; larger heads get `431 Request Header Fields Too Large`.

## Admin API authentication

Set `[api] admin_token` (or `HANGAR_ADMIN_TOKEN`) to require `Authorization: Bearer <token>` on every `/admin/*` endpoint. Generate one with:

```sh
openssl rand -hex 32
```

The CLI picks the token up automatically from the `HANGAR_ADMIN_TOKEN` env var. With no token configured the admin API is disabled and every `/admin/*` request is refused. Setting `[api] allow_unauthenticated_admin = true` opens it without a token; the server logs a warning at startup, so use it only on a trusted loopback setup.

## Health check

`GET /healthz` on the native HTTP port returns `200 {"status":"ok"}` without auth or rate limiting — point Kubernetes probes or your uptime monitor at it.

`hangar healthcheck -c config.toml` probes that endpoint on loopback, using `[api] bind_addr` and `[tls]` from the given config (defaults when the file is missing), with a 2 s timeout. It exits `0` when the server answers `200` and `1` otherwise, so it works as an exec probe in images without `curl` or `wget`; the Docker image uses it for its `HEALTHCHECK`.

## Security notes

- Protect the `/admin/*` endpoints: set `admin_token` (see above), and/or bind the HTTP API to `127.0.0.1` behind a TLS-terminating reverse proxy.
- The S3 port can be exposed publicly; every request must carry a valid SigV4 signature against an `S3Key`.
- The master key in `config.toml` is sensitive. Use file permissions (`chmod 600`) or inject through `HANGAR_MASTER_KEY` from a secret manager.
- The audit log path is `chmod 0600` by default. Keep it that way.
