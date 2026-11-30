---
title: Quickstart
description: Run Hangar in Docker, create an S3 key and upload a file with the AWS CLI in a few minutes.
---

By the end of this page you have Hangar running in a container, an S3 access key, and a file uploaded with the AWS CLI. You need Docker and the [AWS CLI](https://aws.amazon.com/cli/).

## 1. Prepare the data directory

The S3 API is off by default and the admin API only listens on `127.0.0.1` inside the container, so write a minimal `config.toml` that turns the S3 API on and lets Docker reach the admin API. Keys you leave out keep their default values.

```sh
mkdir -p hangar-data
cat > hangar-data/config.toml <<'EOF'
[api]
bind_addr = "0.0.0.0:8080"

[s3]
enabled = true
EOF
```

The container runs as user `10001`, which must own the directory:

```sh
sudo chown -R 10001:10001 hangar-data
```

## 2. Start the server

```sh
export HANGAR_ADMIN_TOKEN="$(openssl rand -hex 32)"

docker run -d --name hangar \
  -p 127.0.0.1:8080:8080 \
  -p 9000:9000 \
  -e HANGAR_ADMIN_TOKEN \
  -v "$PWD/hangar-data:/data" \
  ghcr.io/sowahq/hangar:latest
```

Port `8080` serves the admin API, published on the host's `127.0.0.1` only. Port `9000` serves the S3 API. The admin token protects the admin API; without one, the admin API stays disabled.

Check that the server is up:

```sh
curl http://127.0.0.1:8080/healthz
```

It answers `{"status":"ok"}`.

## 3. Create an S3 key

The `hangar` binary in the image is also the CLI. It talks to the admin API and reads the admin token from the container environment:

```sh
docker exec hangar hangar s3keys create -p read -p write -p delete
```

The output contains `access_key_id` and `secret_key`. The secret is shown only once, so copy it now.

## 4. Upload with the AWS CLI

```sh
export AWS_ACCESS_KEY_ID="<access_key_id>"
export AWS_SECRET_ACCESS_KEY="<secret_key>"
export AWS_DEFAULT_REGION="us-east-1"

aws --endpoint-url http://127.0.0.1:9000 s3 mb s3://photos
aws --endpoint-url http://127.0.0.1:9000 s3 cp ./photo.jpg s3://photos/
aws --endpoint-url http://127.0.0.1:9000 s3 ls s3://photos/
```

The `photos` bucket and its object now live in `hangar-data/`.

## Next

For a setup you can keep running (Compose, a full config, backups, TLS), continue with [Deploy with Docker](/docs/deploy/docker/).
