# Hangar

Self-hosted object storage in Go. Content-addressed chunks (blake3 + zstd) on Pebble, served via Fiber. Native HTTP API and S3-compatible API on the same storage.

> Full documentation: **[hangar.mth.lc](https://hangar.mth.lc)**

Single-node or cluster mode. Cluster mode (HRW chunk placement RF=2 or Reed-Solomon `k+m`, key-sharded metadata, replicated system state, WAL catchup, anti-entropy, seed-based dynamic membership, zone-aware placement, deep-scrub, secret rotation, optional dRPC TLS) is experimental — see [hangar.mth.lc](https://hangar.mth.lc).

> [!CAUTION]
> Cluster mode is experimental and not recommended for production data yet. Metadata and listing are per-node, writes are acknowledged before full replication, and garbage collection does not sweep in cluster mode.

## Quickstart

```sh
make build
./bin/hangar server -c config.toml
```

A default `config.toml` is generated on first start. The HTTP API binds to `:8080`; the S3 API is disabled by default — enable it in `[s3]`.

### Docker

Pre-built multi-arch image on GHCR:

```sh
docker run --rm -p 8080:8080 -v $(pwd)/data:/data ghcr.io/sowahq/hangar:latest
```

The image is built `FROM scratch` (static binary, CA certificates, no shell) and runs as `uid 10001`, so the mounted directory must belong to that uid. Its `HEALTHCHECK` runs `hangar healthcheck`, which probes `GET /healthz` on the `[api] bind_addr` from the config.

Or build locally:

```sh
make docker
docker run --rm -p 8080:8080 -v $(pwd)/data:/data hangar:dev
```

### Pre-built binaries

Linux / macOS / Windows binaries for tagged releases: [github.com/sowahq/hangar/releases](https://github.com/sowahq/hangar/releases).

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
