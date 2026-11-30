# Hangar

Self-hosted object storage in Go. Content-addressed chunks (blake3 + zstd) on Pebble, served via Fiber. S3-compatible API for data, admin API for management.

> Full documentation: **[hangar.mth.lc](https://hangar.mth.lc)**

Single-node or cluster mode. Cluster mode (HRW chunk placement RF=2 or Reed-Solomon `k+m`, key-sharded metadata, replicated system state, WAL catchup, anti-entropy, seed-based dynamic membership, zone-aware placement, deep-scrub, secret rotation, optional dRPC TLS) is experimental — see [hangar.mth.lc](https://hangar.mth.lc).

> [!CAUTION]
> Cluster mode is experimental and not recommended for production data yet. Metadata and listing are per-node, writes are acknowledged before full replication, and garbage collection does not sweep in cluster mode.

## Quickstart

```sh
make build
./bin/hangar server
```

No config file is needed. The S3 API listens on `:9000`, the admin API on `127.0.0.1:8080`, and data goes to `./data`. On first start Hangar generates an admin token and a master key into `./data/secrets/` and prints the token once. Every key can also be set from the environment (`HANGAR_S3_BIND_ADDR`, `HANGAR_ADMIN_TOKEN_FILE`, ...); `hangar config check` validates a setup without starting the server.

### Docker

Pre-built multi-arch image on GHCR:

```sh
docker run --rm -p 127.0.0.1:8080:8080 -p 9000:9000 -v hangar-data:/data ghcr.io/anclavehq/hangar:latest
docker exec <container> hangar access-key create -p read,write
```

The image keeps data and generated secrets in `/data` and binds the admin API to `0.0.0.0:8080` inside the container, so publish that port on the host's loopback only.

The image is built `FROM scratch` (static binary, CA certificates, no shell) and runs as `uid 10001`, so a bind-mounted directory must belong to that uid. Its `HEALTHCHECK` runs `hangar healthcheck`, which probes `GET /healthz` on the configured `[api] bind_addr`.

Or build locally:

```sh
make docker
docker run --rm -p 127.0.0.1:8080:8080 -p 9000:9000 -v hangar-data:/data hangar:dev
```

### Pre-built binaries

Linux / macOS / Windows binaries for tagged releases: [github.com/anclavehq/hangar/releases](https://github.com/anclavehq/hangar/releases).

## Development

```sh
make test        # tests
make test-race   # race detector
make vet         # static analysis
make fmt         # format
make interop     # S3 interop suite against a throwaway local server
make check       # vet, race tests and S3 interop
```

`tools/bench/run.sh` benchmarks Hangar against RustFS with [warp](https://github.com/minio/warp) (needs Docker and `warp`). Set `WORKLOADS_FILTER="put-1MiB list-1KiB"` and `DURATION=10s` for a quick partial run.

## License

[AGPL-3.0](LICENSE)
