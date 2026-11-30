---
title: Deploy with Docker
description: Run a single-node Hangar with Docker Compose, a production config, buckets and S3 keys.
---

This page takes you from an empty host to a Hangar server you can keep running: a Compose file, the right volume permissions, a production `config.toml`, a first bucket and S3 credentials.

## The image

The image is `ghcr.io/sowahq/hangar`, built for `linux/amd64` and `linux/arm64`. Release tags follow the version number: `vX.Y.Z`, `X.Y.Z`, `X.Y` and `X`. `latest` points to the newest stable release and is not moved by pre-releases.

The image is built from `scratch`. It contains the static `hangar` binary, CA certificates, `/tmp` and `/data`, and nothing else:

- The process runs as user and group `10001`.
- The working directory and volume is `/data`. The server starts with `hangar server -c /data/config.toml`.
- It exposes port `8080`. Publish `9000` yourself when you enable the S3 API.
- There is no shell, so `docker exec hangar sh` fails. Run the CLI directly with `docker exec hangar hangar <command>`.
- Hangar handles `SIGTERM` itself as PID 1, so `docker stop` shuts it down cleanly without an init process.
- A built-in `HEALTHCHECK` runs `hangar healthcheck -c /data/config.toml`. It reads `[api] bind_addr` and `[tls]` from the config and probes `GET /healthz` on loopback, so the health status stays right when you change the API port or turn on TLS.

## 1. Prepare the data directory

The container user must be able to read and write the bind-mounted directory. Otherwise startup fails with `permission denied` on `/data/config.toml`.

```sh
mkdir -p /srv/hangar/data
sudo chown -R 10001:10001 /srv/hangar/data
```

If you prefer that new files inherit the permission automatically, use a default ACL instead:

```sh
sudo setfacl -R  -m u:10001:rwX /srv/hangar
sudo setfacl -R -dm u:10001:rwX /srv/hangar
```

## 2. Generate the secrets

Hangar reads two secrets from the environment:

- `HANGAR_ADMIN_TOKEN` protects the admin API. Without it, the admin API answers `503` and the CLI cannot manage buckets or keys.
- `HANGAR_MASTER_KEY` enables SSE-S3 encryption. It must be the base64 encoding of 32 bytes.

Put both in a `.env` file next to the Compose file:

```sh
echo "HANGAR_ADMIN_TOKEN=$(openssl rand -hex 32)" > .env
echo "HANGAR_MASTER_KEY=$(openssl rand -base64 32)" >> .env
chmod 600 .env
```

Keep a copy of the master key outside the server. With the built-in KMS backend, objects encrypted with SSE-S3 or SSE-KMS cannot be read without it, and neither can S3 key secrets stored while it was set.

## 3. Write the Compose file

```yaml
services:
  hangar:
    image: ghcr.io/sowahq/hangar:latest
    container_name: hangar
    restart: unless-stopped
    ports:
      - "127.0.0.1:8080:8080"
      - "9000:9000"
    volumes:
      - /srv/hangar/data:/data
    environment:
      - HANGAR_ADMIN_TOKEN=${HANGAR_ADMIN_TOKEN}
      - HANGAR_MASTER_KEY=${HANGAR_MASTER_KEY}
```

Port `8080` serves the admin API, which controls the whole server. It needs the admin token, and the mapping above publishes it on the host's `127.0.0.1` only: keep it there or on a private network. Port `9000` serves the S3 API. Every request there needs a valid SigV4 signature, except reads of public buckets, so it can face the network. Put TLS in front of it, see [TLS and reverse proxy](/docs/deploy/tls/).

## 4. Write the configuration

On first start Hangar writes a `config.toml` with every default, and the S3 API stays off. Write your own file to `/srv/hangar/data/config.toml` before the first start instead:

```toml
data_directory = "data"

[api]
# The default 127.0.0.1:8080 is unreachable through the port mapping.
bind_addr = "0.0.0.0:8080"

[storage]
# Refuse uploads before the filesystem is 95% full.
min_free_pct = 5

[scrub]
# Weekly integrity check, limited to 50 MiB/s of disk reads.
interval_hours     = 168
rate_bytes_per_sec = 52428800

[s3]
enabled   = true
bind_addr = ":9000"
region    = "us-east-1"

[lifecycle]
# Apply per-bucket lifecycle rules once a day.
enabled        = true
interval_hours = 24
```

`data_directory` is relative to the working directory, so data lands in `/data/data` inside the container. Keys you leave out keep their defaults. See [Configuration](/docs/configure/configuration/) for every key.

Start the server and follow the logs:

```sh
docker compose up -d
docker compose logs -f hangar
```

## 5. Create a bucket

The CLI inside the container talks to the admin API on `http://localhost:8080` and picks up `HANGAR_ADMIN_TOKEN` from the container environment:

```sh
docker exec hangar hangar bucket create photos
docker exec hangar hangar bucket list
```

Add `--public` to let anyone read the bucket without credentials, for example for [static website hosting](/docs/s3/website/):

```sh
docker exec hangar hangar bucket create --public assets
```

Switch an existing bucket between public and private:

```sh
docker exec hangar hangar bucket public assets
docker exec hangar hangar bucket public --off assets
```

Limit a bucket's total size or object count with a quota. `0` means unlimited:

```sh
docker exec hangar hangar bucket quota --max-bytes 10737418240 --max-objects 100000 photos
```

Uploads are refused once the quota is reached.

Flags go before the bucket name. The CLI stops reading flags at the first positional argument, so `bucket create assets --public` creates a private bucket.

To run the CLI from another machine, reach the admin port through an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 your-server`), or publish it on a private address, then set `HANGAR_SERVER` and `HANGAR_ADMIN_TOKEN` in your shell instead of passing `--server` each time.

## 6. Create S3 credentials

```sh
docker exec hangar hangar s3keys create -p read -p write -p delete
```

The output contains `access_key_id` and `secret_key`. The secret is shown only once. To limit a key to some buckets, repeat `-b`:

```sh
docker exec hangar hangar s3keys create -p read -p write -b photos -b assets
```

[Admin token and S3 keys](/docs/configure/access/) explains each permission and how to change or revoke a key.

## 7. Connect an S3 client

Point any S3 client at port `9000` with the key pair.

AWS CLI:

```sh
export AWS_ACCESS_KEY_ID="<access_key_id>"
export AWS_SECRET_ACCESS_KEY="<secret_key>"
export AWS_DEFAULT_REGION="us-east-1"

aws --endpoint-url http://your-server:9000 s3 cp photo.jpg s3://photos/
aws --endpoint-url http://your-server:9000 s3 ls s3://photos/
```

rclone (`~/.config/rclone/rclone.conf`):

```ini
[hangar]
type = s3
provider = Other
access_key_id = <access_key_id>
secret_access_key = <secret_key>
endpoint = http://your-server:9000
```

```sh
rclone copy ./backups hangar:photos/backups
```

Other SDKs work the same way: set the endpoint, turn on path-style addressing if the SDK asks for it, and use the key pair. See [S3 API](/docs/reference/s3-api/) for examples per language.

## 8. Before you rely on it

- **Backups.** `hangar backup create` needs the server stopped. Follow [Backup and restore](/docs/operate/backup-restore/) rather than copying the directory while the server runs.
- **TLS.** Serve the S3 port over HTTPS, natively or through a reverse proxy. See [TLS and reverse proxy](/docs/deploy/tls/).
- **Upgrades.** Pin a release tag instead of `latest`, and read the [changelog](/docs/project/changelog/) before you move to a new one.
- **Monitoring.** Turn on [metrics](/docs/operate/metrics/) if you run Prometheus. They listen on `127.0.0.1:9100` by default, which is unreachable from outside the container: set `[metrics] bind_addr = ":9100"` and publish the port on a private address.

## Limits

- One server process per data directory. A second `hangar server` pointed at the same directory fails to start, so never run two containers on the same volume.
- `hangar backup create` needs the server stopped, and `hangar backup restore` needs an empty data directory. There is no online or incremental backup.
- The image has no shell and no package manager. Debug from the host, or run the CLI with `docker exec hangar hangar <command>`.

## Next

Put TLS in front of the server: [TLS and reverse proxy](/docs/deploy/tls/).
