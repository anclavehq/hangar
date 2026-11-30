---
title: Quickstart
description: Run Hangar in Docker with no configuration, create an S3 key and upload a file with the AWS CLI in a few minutes.
---

By the end of this page you have Hangar running in a container, an S3 access key, and a file uploaded with the AWS CLI. You need Docker and the [AWS CLI](https://aws.amazon.com/cli/). No configuration file is needed.

## 1. Start the server

```sh
docker volume create hangar-data

docker run -d --name hangar \
  -p 127.0.0.1:8080:8080 \
  -p 9000:9000 \
  -v hangar-data:/data \
  ghcr.io/anclavehq/hangar:latest
```

Port `9000` serves the S3 API. Port `8080` serves the admin API, published on the host's `127.0.0.1` only. On first start Hangar generates an admin token and a master key into `/data/secrets/` and prints the token once in the logs.

Check that the server is up:

```sh
curl http://127.0.0.1:8080/healthz
```

It answers `{"status":"ok"}`.

## 2. Create an S3 key

The `hangar` binary in the image is also the CLI. Inside the container it finds the generated token in `/data/secrets/admin-token` on its own:

```sh
docker exec hangar hangar access-key create -p read,write,delete
```

The output shows the access key ID and the secret key. The secret is shown only once, so copy it now.

To call the admin API from the host instead, take the token from the output of the first start:

```sh
docker logs hangar 2>/dev/null | head -n 3
```

## 3. Upload with the AWS CLI

```sh
export AWS_ACCESS_KEY_ID="<access_key_id>"
export AWS_SECRET_ACCESS_KEY="<secret_key>"
export AWS_DEFAULT_REGION="us-east-1"

aws --endpoint-url http://127.0.0.1:9000 s3 mb s3://photos
aws --endpoint-url http://127.0.0.1:9000 s3 cp ./photo.jpg s3://photos/
aws --endpoint-url http://127.0.0.1:9000 s3 ls s3://photos/
```

The `photos` bucket and its object now live in the `hangar-data` volume.

## Without Docker

The same works with the binary on its own:

```sh
hangar server
```

Data, the database and the generated secrets go to `./data`. In another terminal, in the same directory:

```sh
hangar access-key create -p read,write,delete
```

## Next

For a setup you can keep running (Compose, secrets outside the data, backups, TLS), continue with [Deploy with Docker](/docs/deploy/docker/). Every setting is described in [Configuration](/docs/configure/configuration/).
