---
title: Deploy with Docker
description: Run a single-node Hangar with Docker Compose, a production config, buckets and S3 keys.
---

This page takes you from an empty host to a Hangar server you can keep running: a Compose file, the right volume permissions, secrets kept outside the data, a first bucket and S3 credentials.

## The image

The image is `ghcr.io/anclavehq/hangar`, built for `linux/amd64` and `linux/arm64`. Release tags follow the version number: `vX.Y.Z`, `X.Y.Z`, `X.Y` and `X`. `latest` points to the newest stable release and is not moved by pre-releases.

The image is built from `scratch`. It contains the static `hangar` binary, CA certificates, `/tmp` and `/data`, and nothing else:

- The process runs as user and group `10001`.
- The working directory and volume is `/data`. The server starts with `hangar server -c /data/config.toml`; the file is optional.
- The image sets `HANGAR_DATA_DIRECTORY=/data` and `HANGAR_API_BIND_ADDR=0.0.0.0:8080`: data, the database and generated secrets live directly in `/data`, and the admin API listens on every interface of the container's own network. Publish it on the host's loopback only (`-p 127.0.0.1:8080:8080`). Environment variables win over the file, so change these two with `-e`, not in `config.toml`.
- It exposes port `8080` (admin API) and `9000` (S3 API).
- There is no shell, so `docker exec hangar sh` fails. Run the CLI directly with `docker exec hangar hangar <command>`.
- Hangar handles `SIGTERM` itself as PID 1, so `docker stop` shuts it down cleanly without an init process.
- A built-in `HEALTHCHECK` runs `hangar healthcheck -c /data/config.toml`. It reads `[api] bind_addr` and `[tls]` from the same file and environment as the server and probes `GET /healthz` on loopback, so the health status stays right when you change the API port or turn on TLS.

## 1. Prepare the data directory

The container user must be able to read and write the bind-mounted directory. Otherwise startup fails with `permission denied` in `/data`. A named Docker volume needs no preparation.

```sh
mkdir -p /srv/hangar/data
sudo chown -R 10001:10001 /srv/hangar/data
```

If you prefer that new files inherit the permission automatically, use a default ACL instead:

```sh
sudo setfacl -R  -m u:10001:rwX /srv/hangar
sudo setfacl -R -dm u:10001:rwX /srv/hangar
```

## 2. Decide where the secrets live

Hangar needs an admin token, which protects the admin API, and a master key, which seals the built-in KMS keys and the stored S3 key secrets. With neither set, the first start generates both into `/data/secrets/` and prints the token once in `docker logs hangar`. That is enough to try Hangar.

For a server you keep, generate them yourself and keep the master key outside the data volume, so a copy of the volume alone does not expose the S3 key secrets:

```sh
mkdir -p /srv/hangar/secrets
openssl rand -hex 32    > /srv/hangar/secrets/admin-token
openssl rand -base64 32 > /srv/hangar/secrets/master-key
sudo chown -R 10001:10001 /srv/hangar/secrets
sudo chmod 600 /srv/hangar/secrets/*
```

Keep a copy of the master key outside the server. With the built-in KMS backend, objects encrypted with SSE-S3 or SSE-KMS cannot be read without it, and neither can S3 key secrets stored under it. To keep a server that already generated its own key, copy `/srv/hangar/data/secrets/master-key` instead of creating a new one.

## 3. Write the Compose file

```yaml
services:
  hangar:
    image: ghcr.io/anclavehq/hangar:latest
    container_name: hangar
    restart: unless-stopped
    ports:
      - "127.0.0.1:8080:8080"
      - "9000:9000"
    volumes:
      - /srv/hangar/data:/data
    environment:
      HANGAR_ADMIN_TOKEN_FILE: /run/secrets/admin-token
      HANGAR_MASTER_KEY_FILE: /run/secrets/master-key
    secrets:
      - admin-token
      - master-key

secrets:
  admin-token:
    file: /srv/hangar/secrets/admin-token
  master-key:
    file: /srv/hangar/secrets/master-key
```

Port `8080` serves the admin API, which controls the whole server. The mapping above publishes it on the host's `127.0.0.1` only: keep it there or on a private network. Port `9000` serves the S3 API. Every request there needs a valid SigV4 signature, except reads of public buckets, so it can face the network. Put TLS in front of it, see [TLS and reverse proxy](/docs/deploy/tls/).

## 4. Tune the configuration

The defaults need no file. To change a setting, set its environment variable in the Compose file, or write `/srv/hangar/data/config.toml` (`docker exec hangar hangar config init` writes a commented one):

```toml
[storage]
# Refuse uploads before the filesystem is 95% full.
min_free_pct = 5

[scrub]
# Weekly integrity check, limited to 50 MiB/s of disk reads.
interval           = "168h"
rate_bytes_per_sec = 52428800
```

The same settings as environment variables:

```yaml
    environment:
      HANGAR_STORAGE_MIN_FREE_PCT: "5"
      HANGAR_SCRUB_INTERVAL: 168h
      HANGAR_SCRUB_RATE_BYTES_PER_SEC: "52428800"
```

Check the result before you restart, then start the server and follow the logs:

```sh
docker compose run --rm hangar config check
docker compose up -d
docker compose logs -f hangar
```

See [Configuration](/docs/configure/configuration/) for every key.

### Upgrading from an older image

Older images kept data in `/data/data`. The server now refuses to start on such a volume with an error that names the directory, rather than open an empty one. Either set `HANGAR_DATA_DIRECTORY=/data/data`, or stop the container and move the contents of `/data/data` up one level. A `config.toml` written by an older first start still loads; run `hangar config check` to see the removed keys it still sets. For the other changes, follow [Upgrading to 0.16](/docs/deploy/upgrade/), then [Upgrading to 0.17](/docs/deploy/upgrade-0-17/).

## 5. Create a bucket

The CLI inside the container talks to the admin API on `http://127.0.0.1:8080`. It reads the token from `HANGAR_ADMIN_TOKEN`, then `HANGAR_ADMIN_TOKEN_FILE`, then the generated `/data/secrets/admin-token`, so it works with either setup from step 2:

```sh
docker exec hangar hangar bucket create photos
docker exec hangar hangar bucket list
```

Add `--public` to let anyone read the bucket without credentials, for example for [static website hosting](/docs/s3/website/):

```sh
docker exec hangar hangar bucket create assets --public
```

Switch an existing bucket between public and private:

```sh
docker exec hangar hangar bucket public set assets --enabled=true
docker exec hangar hangar bucket public set assets --enabled=false
```

Limit a bucket's total size or object count with a quota. `0` means unlimited, and a limit you leave out keeps its value:

```sh
docker exec hangar hangar bucket quota set photos --max-bytes 10737418240 --max-objects 100000
docker exec hangar hangar bucket quota get photos
```

Uploads are refused once the quota is reached.

To run the CLI from another machine, reach the admin port through an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 your-server`), or publish it on a private address, then set `HANGAR_SERVER` and `HANGAR_ADMIN_TOKEN` (or `HANGAR_ADMIN_TOKEN_FILE`) in your shell instead of passing `--server` each time.

## 6. Create S3 credentials

```sh
docker exec hangar hangar access-key create -p read,write,delete
```

The output shows the access key ID and the secret key. The secret is shown only once. To limit a key to some buckets, repeat `-b`:

```sh
docker exec hangar hangar access-key create -p read,write -b photos -b assets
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

- **Backups.** `hangar backup create` needs the server stopped. It copies `/data/secrets` when the secrets were generated there. Follow [Backup and restore](/docs/operate/backup-restore/) rather than copying the directory while the server runs.
- **TLS.** Serve the S3 port over HTTPS, natively or through a reverse proxy. See [TLS and reverse proxy](/docs/deploy/tls/).
- **Upgrades.** Pin a release tag instead of `latest`, and read the [changelog](/docs/project/changelog/) before you move to a new one.
- **Monitoring.** Turn on [metrics](/docs/operate/metrics/) if you run Prometheus. They listen on `127.0.0.1:9100` by default, which is unreachable from outside the container: set `HANGAR_METRICS_BIND_ADDR=:9100` and publish the port on a private address.

## Limits

- One server process per data directory. A second `hangar server` pointed at the same directory fails to start, so never run two containers on the same volume.
- `hangar backup create` needs the server stopped, except `--cluster` on a running cluster, and `hangar backup restore` needs an empty data directory. There is no incremental backup.
- The image has no shell and no package manager. Debug from the host, or run the CLI with `docker exec hangar hangar <command>`.

## Next

Put TLS in front of the server: [TLS and reverse proxy](/docs/deploy/tls/).
