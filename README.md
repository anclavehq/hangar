<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/logo-dark.svg">
    <img src=".github/assets/logo.svg" width="124" alt="Hangar">
  </picture>
</p>

<h1 align="center">Hangar</h1>

<p align="center">
  S3-compatible object storage in a single Go binary, with inline deduplication.<br>
  <a href="https://hangar.mth.lc">Documentation</a> ·
  <a href="https://github.com/anclavehq/hangar/releases">Releases</a> ·
  <a href="https://hangar.mth.lc/docs/project/benchmarks/">Benchmarks</a>
</p>

Identical data is written to disk once, so repeated uploads and near-copies cost a fraction of their size. Hangar runs on modest hardware, from a Raspberry Pi with one disk to a server with several drives.

## Features

- **S3 API:** SigV4 and presigned URLs, multipart uploads, versioning, Object Lock, lifecycle rules, CORS, bucket policies, static website hosting, event notifications to webhooks and bucket replication to any S3-compatible store.
- **Encryption:** SSE-S3, SSE-KMS and SSE-C with AES-256-GCM, through the built-in KMS, HashiCorp Vault Transit or MinIO KES.
- **Several drives on one node:** list them in `[storage] drives` and Hangar spreads every chunk over them with erasure coding, and mirrors the metadata store on them, so the node keeps serving its data when drives fail.
- **Small footprint:** a 10 MB image and about 5 MiB of memory when idle.
- **Operations:** one static binary, an admin API on loopback by default, a CLI for humans and scripts, backup and restore, integrity scrub, disk safeguards, an audit log and Prometheus metrics.

Cluster mode, across several nodes, is in Beta: see [Cluster mode](https://hangar.mth.lc/docs/cluster/overview/).

## Quickstart

```sh
docker run -d --name hangar -p 127.0.0.1:8080:8080 -p 9000:9000 -v hangar-data:/data ghcr.io/anclavehq/hangar:latest
docker exec hangar hangar access-key create -p read,write
```

The S3 API listens on `9000` and the admin API on `8080`, published on the host's loopback only. On first start Hangar generates an admin token and a master key into `/data/secrets/`; the CLI inside the container finds the token on its own. No config file is needed: every key can be set from the environment (`HANGAR_S3_BIND_ADDR`, `HANGAR_ADMIN_TOKEN_FILE`, ...), and `hangar config check` validates a setup without starting the server.

Point any S3 client at it with the key you just created:

```sh
aws --endpoint-url http://127.0.0.1:9000 s3 mb s3://photos
aws --endpoint-url http://127.0.0.1:9000 s3 cp ./photo.jpg s3://photos/
```

The image is built `FROM scratch` (static binary, CA certificates, no shell) for `linux/amd64` and `linux/arm64`, and runs as `uid 10001`, so a bind-mounted directory must belong to that uid.

Binaries for Linux, macOS and Windows are on the [releases page](https://github.com/anclavehq/hangar/releases).

Upgrading from 0.15: follow [Upgrading to 0.16](https://hangar.mth.lc/docs/deploy/upgrade/). The image moved from `ghcr.io/sowahq/hangar` to `ghcr.io/anclavehq/hangar`.

## Benchmarks

Against RustFS and MinIO on the same machine, each capped at 2 CPUs and 2 GiB: 4× less disk for data with duplicates, about half the memory of RustFS, 2.6× MinIO's throughput on small writes and 4× faster listings. Methodology and every figure: [Benchmarks](https://hangar.mth.lc/docs/project/benchmarks/). Reproduce them with `tools/bench/run.sh` (needs Docker and [warp](https://github.com/minio/warp)).

## Development

```sh
make build       # bin/hangar
make run         # run the server from source
make test        # tests
make test-race   # race detector
make vet         # static analysis
make fmt         # format
make interop     # S3 interop suite against a throwaway local server
make check       # vet, race tests and S3 interop
make docker      # build the image, tagged with the git version
```

## License

[AGPL-3.0](LICENSE)
