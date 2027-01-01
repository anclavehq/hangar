---
title: Admin token and S3 keys
description: Set the admin token for the admin API, and create, update and revoke the S3 access keys that applications use.
---

This page shows you the two kinds of credentials Hangar uses, what each one can do, and how to create, change and revoke them from the CLI or the admin API.

| Credential | Used on | Scope | Created with |
|---|---|---|---|
| Admin token | The admin API on port `8080` | The whole server | Generated on first start, or `HANGAR_ADMIN_TOKEN`, `HANGAR_ADMIN_TOKEN_FILE` or `config.toml` |
| S3 key | The S3 API | All buckets, or a list of buckets | `hangar access-key create` |

Applications only ever get S3 keys. The admin token is for operators and the `hangar` CLI.

## Admin token

The admin token protects every `/admin/*` endpoint: buckets, bucket settings, S3 keys, SSE and KMS keys, replication, the audit log and cluster management. The `hangar` CLI uses it for all of these commands.

When no token is configured, the server generates one on first start, saves it to `<data_directory>/secrets/admin-token` (mode `0600`) and prints it once to standard output. To choose it yourself, pass it through `HANGAR_ADMIN_TOKEN`, through a file named by `HANGAR_ADMIN_TOKEN_FILE`, or set `[api] admin_token` in `config.toml`. The environment wins over the file, and a configured token is never replaced by a generated one. The token must be at least 32 characters; a shorter one stops the server at startup.

```sh
export HANGAR_ADMIN_TOKEN="$(openssl rand -hex 32)"
```

Requests send it as a bearer token:

```sh
curl -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" http://localhost:8080/admin/buckets
```

- A missing or wrong token gets `401`. After 10 wrong tokens within a minute, the client IP gets `429` for the rest of that minute; the right token is still accepted.
- `[api] allow_unauthenticated_admin = true` skips the generated token and opens the admin API without one. The server only accepts it when `[api] bind_addr` is a loopback address, such as the default `127.0.0.1:8080`.
- The server reads the token at startup. To change it, update the variable or the file and restart.

### Configure the CLI

The CLI commands that call the admin API (`status`, `bucket`, `lifecycle`, `replication`, `access-key`, `kms`, `audit`, `cluster`) read these environment variables:

| Variable | Default | Purpose |
|---|---|---|
| `HANGAR_SERVER` | `http://127.0.0.1:8080` | Admin API URL. Same as `--server` or `-s` on each command. |
| `HANGAR_ADMIN_TOKEN` | none | Sent as the bearer token. |
| `HANGAR_ADMIN_TOKEN_FILE` | none | File holding the token, read when `HANGAR_ADMIN_TOKEN` is unset. |
| `HANGAR_DATA_DIRECTORY` | `data` | Without either variable above, and when the server URL is a loopback address, the CLI reads `secrets/admin-token` under this directory if it exists. |

```sh
export HANGAR_SERVER="https://hangar.internal:8080"
export HANGAR_ADMIN_TOKEN="<admin token>"
hangar bucket list
```

Inside the Docker container the CLI finds the token on its own, whether it was generated into `/data/secrets/admin-token` or passed with `HANGAR_ADMIN_TOKEN` or `HANGAR_ADMIN_TOKEN_FILE`, so `docker exec hangar hangar <command>` works as is.

Commands print a table by default. Add `-o json` to get one JSON document on stdout, for scripts. Deletes ask for confirmation on a terminal; in a script, pass `--yes`. See the [CLI reference](/docs/reference/cli/) for every command.

## Permissions

S3 keys take five permissions:

| Permission | Grants |
|---|---|
| `read` | List buckets and objects, download objects, read bucket and object settings. |
| `write` | Create buckets, upload and copy objects, multipart uploads, browser POST uploads, change bucket and object settings except the bucket policy, Public Access Block and replication rules. |
| `delete` | Delete objects and buckets. |
| `admin` | Everything above. Also sets and deletes bucket policies, Public Access Block and replication rules, and bypasses Object Lock governance retention. A bucket policy cannot grant these. |
| `replication` | Writes from a [replication](/docs/s3/replication/) source keep the source version id and time, in the buckets the key can access. Combine it with `read`, `write` and `delete`. |

The `admin` permission on an S3 key does not open the admin API. Only the admin token does.

To authorize people or teams with named users, groups and policies instead of these permissions, see [Users, groups and policies](/docs/operate/iam/).

## S3 keys

An S3 key is an access key ID and a secret key, used by S3 clients to sign requests with SigV4.

Create a key for all buckets:

```sh
hangar access-key create -p read,write,delete
```

Restrict it to some buckets by repeating `-b`:

```sh
hangar access-key create -p read,write -b photos -b backups
```

The output shows the access key ID, the secret key, the permissions, the buckets and the creation time; with `-o json` the fields are `access_key_id`, `secret_key`, `permissions`, `buckets` and `created_at`. The secret is shown only once. A key with an empty `buckets` list works on every bucket, including buckets created later. A restricted key only sees its buckets in `ListBuckets`.

List keys. Secrets are never shown again:

```sh
hangar access-key list
hangar access-key get <access_key_id>
```

Change the permissions or the bucket list of a key. What you do not pass is kept: `-p` replaces the permissions, `-b` replaces the bucket list, and `--all-buckets` gives the key access to all buckets. The secret stays the same:

```sh
hangar access-key update <access_key_id> -p read
hangar access-key update <access_key_id> -b photos
hangar access-key update <access_key_id> --all-buckets
```

Revoke a key:

```sh
hangar access-key delete <access_key_id>
```

### Replacing bucket tokens

Releases up to 0.15 also had bucket tokens for a native object API on port `8080`. Both are gone: the server deletes stored bucket tokens at startup and logs how many it removed. Give each application that used a token an S3 key restricted to the same bucket and the same permissions, and point it at the S3 API:

```sh
hangar access-key create -p read,write -b photos
```

## Deleting a bucket

Deleting a bucket, with or without `--force`, revokes the access granted to it:

- The bucket is removed from the `buckets` list of every S3 key restricted to it. The key keeps its other buckets.
- A key whose last bucket was removed keeps an empty list and works on no bucket. `hangar access-key list` shows its buckets as `none (revoked)`, and `-o json` as `"buckets_revoked": true`. Give it buckets again with `hangar access-key update <access_key_id> -b <bucket>` or `--all-buckets`, or delete it.

A bucket created later with the same name is not granted back to restricted keys. Keys for all buckets are not changed and work on the new bucket.

Changes and revocations apply to the next request.

### Public buckets

A public bucket accepts some requests without a signature: on the S3 API, anonymous `GET` and `HEAD` requests can read objects but not list the bucket. Every write and delete still needs credentials. Make a bucket public with `hangar bucket create <name> --public` or `hangar bucket public set <name> --enabled=true`, and private again with `hangar bucket public set <name> --enabled=false`.

## Admin API

The CLI commands above map to these admin endpoints. All of them need the admin token and take and return JSON.

| Method and path | Body | Answer |
|---|---|---|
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

- There are no users, groups or ACLs. Access is the permission list and the bucket list of an S3 key, refined per bucket by [bucket policies](/docs/s3/bucket-policies/).
- There is one admin token per server, with full control.
- When a master key is configured, Hangar encrypts the S3 key secrets it stores with it. Keys stored that way stop working if you remove or replace the master key.
- An S3 secret key cannot be rotated in place. Create a new key, move your clients, then delete the old one.

## Next

Turn on the features your buckets need, starting with [Versioning](/docs/s3/versioning/).
