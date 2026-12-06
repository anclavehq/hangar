<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/logo-dark.svg">
    <img src=".github/assets/logo.svg" width="124" alt="Hangar">
  </picture>
</p>

<h1 align="center">Hangar</h1>

<p align="center">
  S3-compatible object storage in a single binary, with inline deduplication.<br>
  <a href="https://hangar.mth.lc">Documentation</a> ·
  <a href="https://github.com/anclavehq/hangar/releases">Releases</a> ·
  <a href="https://hangar.mth.lc/docs/project/benchmarks/">Benchmarks</a>
</p>

Identical data is written to disk once, as it arrives, so repeated uploads and near-copies cost a fraction of their size. Hangar runs on modest hardware, from a Raspberry Pi with one disk to a server with several drives.

## Features

- **Stored once:** 4× less disk than RustFS and MinIO on data with duplicates.
- **Speaks S3:** works with the AWS CLI, the AWS SDKs and other S3 clients.
- **Safe:** encryption at rest, versioning, Object Lock and replication.
- **Several drives:** spread data over the disks of one machine and keep serving when one fails.
- **Light:** a 10 MB image and about 5 MiB of memory when idle.

## Quickstart

```sh
docker run -d --name hangar -p 127.0.0.1:8080:8080 -p 9000:9000 -v hangar-data:/data ghcr.io/anclavehq/hangar:latest
docker exec hangar hangar access-key create -p read,write
```

Point any S3 client at `http://127.0.0.1:9000` with the printed keys. See the [quickstart](https://hangar.mth.lc/docs/start/quickstart/) for the next steps, and [Upgrading to 0.17](https://hangar.mth.lc/docs/deploy/upgrade-0-17/) if you run an older version.

## License

Hangar is free software under the [AGPL-3.0](LICENSE).

- Running Hangar unmodified, at home or in a company, asks nothing of you.
- Changing it and running it inside your own organization asks nothing either.
- Changing it and offering it as a service to others means publishing your changes under the AGPL-3.0.
