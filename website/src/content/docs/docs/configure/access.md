---
title: Tokens and S3 keys
description: Set the admin token, create bucket tokens for the native API, and create, update and revoke S3 access keys.
---

This page shows you the three kinds of credentials Hangar uses, what each one can do, and how to create, change and revoke them from the CLI or the admin API.

| Credential | Used on | Scope | Created with |
|---|---|---|---|
| Admin token | `/admin/*` on the native HTTP port | The whole server | `config.toml` or `HANGAR_ADMIN_TOKEN` |
| Bucket token | Object routes of the native HTTP API | One bucket | `hangar tokens create` |
| S3 key | The S3 API | All buckets, or a list of buckets | `hangar s3keys create` |

## Admin token

The admin token protects every `/admin/*` endpoint: buckets, bucket settings, tokens, S3 keys, SSE keys, the audit log and cluster management. The `hangar` CLI uses it for all of these commands.

Generate a token and pass it to the server through the environment, or set `[api] admin_token` in `config.toml`. The environment variable wins when both are set.

```sh
export HANGAR_ADMIN_TOKEN="$(openssl rand -hex 32)"
```

Requests send it as a bearer token:

```sh
curl -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/buckets
```

- A missing or wrong token gets `401`.
- With no token configured, every `/admin/*` request gets `503`. Setting `[api] allow_unauthenticated_admin = true` opens the admin API without a token instead; use it only when the port is bound to loopback.
- The server reads the token at startup. To change it, update the variable or the file and restart.

### Configure the CLI

The CLI commands that call the admin API (`bucket`, `tokens`, `s3keys`, `sse`, `audit`, `status`, `cluster`) read two environment variables:

| Variable | Default | Purpose |
|---|---|---|
| `HANGAR_SERVER` | `http://localhost:8080` | Native HTTP API URL. Same as `--server` or `-s` on each command. |
| `HANGAR_ADMIN_TOKEN` | none | Sent as the bearer token. |

```sh
export HANGAR_SERVER="https://hangar.internal:8080"
export HANGAR_ADMIN_TOKEN="<admin token>"
hangar bucket list
```

Inside the Docker container both are already right when you start the container with `-e HANGAR_ADMIN_TOKEN`, so `docker exec hangar hangar <command>` works as is.

Flags go before positional arguments: `hangar tokens create -p read photos`, not `hangar tokens create photos -p read`.

## Permissions

Bucket tokens and S3 keys share four permissions. S3 keys have a fifth, `replication`:

| Permission | Grants |
|---|---|
| `read` | List buckets and objects, download objects, read bucket and object settings. |
| `write` | Create buckets, upload and copy objects, multipart uploads, browser POST uploads, change bucket and object settings except the bucket policy, Public Access Block and replication rules. |
| `delete` | Delete objects and buckets. |
| `admin` | Everything above. On S3 keys, also sets and deletes bucket policies, Public Access Block and replication rules, and bypasses Object Lock governance retention. A bucket policy cannot grant these. |
| `replication` | S3 keys only. Writes from a [replication](/docs/s3/replication/) source keep the source version id and time. Combine it with `read`, `write` and `delete`. |

Bucket-level actions, such as creating a bucket or changing its settings, exist only on the S3 API, so they apply to S3 keys. The `admin` permission on a token or an S3 key does not open the admin API. Only the admin token does.

## Bucket tokens

A bucket token gives access to one bucket on the native HTTP API. It cannot be used on the S3 API.

Create one with at least one permission. The bucket must exist:

```sh
hangar tokens create -p read -p write photos
```

The output contains `token`, `id`, `permissions` and `bucket`. The `token` value is shown only once; Hangar stores a hash of it.

Use it as a bearer token:

```sh
TOKEN="<token>"

curl -T photo.jpg -H "Authorization: Bearer $TOKEN" http://localhost:8080/photos/photo.jpg
curl -H "Authorization: Bearer $TOKEN" http://localhost:8080/photos/photo.jpg -o photo.jpg
curl -H "Authorization: Bearer $TOKEN" http://localhost:8080/photos
curl -X DELETE -H "Authorization: Bearer $TOKEN" http://localhost:8080/photos/photo.jpg
```

List and revoke tokens by bucket and `id`:

```sh
hangar tokens list photos
hangar tokens delete photos <id>
```

A revoked token is refused on the next request. Tokens cannot be edited: create a new one and delete the old one.

The routes and request formats are in the [HTTP API reference](/docs/reference/http-api/).

## S3 keys

An S3 key is an access key ID and a secret key, used by S3 clients to sign requests with SigV4.

Create a key for all buckets:

```sh
hangar s3keys create -p read -p write -p delete
```

Restrict it to some buckets by repeating `-b`:

```sh
hangar s3keys create -p read -p write -b photos -b backups
```

The output contains `access_key_id`, `secret_key`, `permissions`, `buckets` and `created_at`. The secret is shown only once. A key with an empty `buckets` list works on every bucket, including buckets created later. A restricted key only sees its buckets in `ListBuckets`.

List keys. Secrets are never shown again:

```sh
hangar s3keys list
```

Change the permissions or the bucket list of a key. The new values replace the old ones, `-p` is required, and leaving out `-b` gives the key access to all buckets. The secret stays the same:

```sh
hangar s3keys update -p read -b photos <access_key_id>
```

Revoke a key:

```sh
hangar s3keys delete <access_key_id>
```

## Deleting a bucket

Deleting a bucket, with or without `--force`, revokes the access granted to it:

- Every token of the bucket is deleted.
- The bucket is removed from the `buckets` list of every S3 key restricted to it. The key keeps its other buckets.
- A key whose last bucket was removed keeps an empty list and works on no bucket. `hangar s3keys list` shows it with `"buckets_revoked": true`. Give it buckets again with `hangar s3keys update`, or delete it.

A bucket created later with the same name starts with no tokens, and restricted keys do not regain it. Keys for all buckets are not changed and work on the new bucket.

Changes and revocations apply to the next request.

### Public buckets

A public bucket accepts some requests without a token or a signature. On the S3 API, anonymous `GET` and `HEAD` requests can read objects but not list the bucket. On the native HTTP API, anonymous `GET` and `HEAD` requests can read objects and list the bucket, but not request versions or multipart uploads. Every write and delete still needs credentials. Make a bucket public with `hangar bucket create --public <name>` or `hangar bucket public <name>`, and private again with `hangar bucket public --off <name>`.

## Admin API

The CLI commands above map to these admin endpoints. All of them need the admin token and take and return JSON.

| Method and path | Body | Answer |
|---|---|---|
| `POST /admin/buckets/:bucket/tokens` | `{"permissions": ["read"]}` | `201` with `token`, `id`, `permissions`, `bucket` |
| `GET /admin/buckets/:bucket/tokens` | | `200` with `tokens` and `count` |
| `DELETE /admin/buckets/:bucket/tokens/:id` | | `204` |
| `POST /admin/s3keys` | `{"permissions": ["read"], "buckets": ["photos"]}` | `201` with `access_key_id`, `secret_key`, `permissions`, `buckets`, `created_at` |
| `GET /admin/s3keys` | | `200` with `keys` (no secrets) and `count` |
| `PATCH /admin/s3keys/:id` | `{"permissions": ["read"], "buckets": []}` | `200` with the updated key, without the secret |
| `DELETE /admin/s3keys/:id` | | `204` |

`permissions` must list at least one of `read`, `write`, `delete`, `admin` and `replication`; an unknown value is rejected. `buckets` is optional on `POST` and replaces the list on `PATCH`; empty or absent means all buckets.

```sh
curl -X POST http://localhost:8080/admin/s3keys \
  -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"permissions": ["read", "write"], "buckets": ["photos"]}'
```

Every create, update and delete is recorded in the [audit log](/docs/operate/audit/) when it is enabled.

## Limits

- There are no users, groups or ACLs. Access is the permission list of a token or key, plus the bucket list of an S3 key, refined per bucket by [bucket policies](/docs/s3/bucket-policies/) on the S3 API.
- There is one admin token per server, with full control.
- A bucket token covers exactly one bucket. Use an S3 key for access to several buckets.
- When a master key is configured, Hangar encrypts the S3 key secrets it stores with it. Keys stored that way stop working if you remove or replace the master key.
- An S3 secret key cannot be rotated in place. Create a new key, move your clients, then delete the old one.

## Next

Turn on the features your buckets need, starting with [Versioning](/docs/s3/versioning/).
