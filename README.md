<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/logo-dark.svg">
    <img src=".github/assets/logo.svg" width="124" alt="Hangar">
  </picture>
</p>

<h1 align="center">Hangar</h1>

<p align="center">
  S3-compatible object storage in a single binary. Every byte stored once.<br>
  <a href="https://hangar.mth.lc">Documentation</a> ·
  <a href="https://github.com/anclavehq/hangar/releases">Releases</a> ·
  <a href="https://hangar.mth.lc/docs/project/benchmarks/">Benchmarks</a>
</p>

## Features

- Works with the AWS CLI, the AWS SDKs and other S3 clients.
- Identical data is stored once: 4× less disk than RustFS and MinIO on data with duplicates.
- Encryption, versioning, Object Lock, lifecycle rules and replication.
- Several drives on one machine, with data kept safe when a drive fails.
- Light enough for a Raspberry Pi: a 10 MB image and about 5 MiB of memory when idle.

## Quickstart

```sh
docker run -d --name hangar -p 127.0.0.1:8080:8080 -p 9000:9000 -v hangar-data:/data ghcr.io/anclavehq/hangar:latest
docker exec hangar hangar access-key create -p read,write
```

Point any S3 client at `http://127.0.0.1:9000` with the printed keys. See the [quickstart](https://hangar.mth.lc/docs/start/quickstart/) for the next steps, and [Upgrading to 0.16](https://hangar.mth.lc/docs/deploy/upgrade/) if you run an older version.

## License

[AGPL-3.0](LICENSE)
