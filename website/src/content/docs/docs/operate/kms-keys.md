---
title: KMS backends and keys
description: Choose where SSE-S3 and SSE-KMS keys live (built-in, Vault Transit or MinIO KES), then create, rotate, enable and disable those keys.
---

This page shows you how to pick the KMS that holds the keys behind [SSE-S3 and SSE-KMS](/docs/s3/encryption/), and how to create a key per application or tenant, rotate it, re-seal stored objects under its latest version, and disable it to block access to everything encrypted with it.

## Choose a backend

The `[kms]` section of `config.toml` selects one backend for the whole server. The full key list is in the [configuration reference](/docs/configure/configuration/#kms).

| Backend | Where keys live | Rotation | Enable and disable |
|---|---|---|---|
| `local` (default) | In Hangar, encrypted under the [master key](/docs/s3/encryption/#set-the-master-key) | Yes | Yes |
| `vault` | HashiCorp Vault Transit; keys never leave Vault | Yes | No, use Vault policies |
| `kes` | MinIO KES; keys never leave KES | No | No, use KES policies |

`default_key` names the key SSE-S3 uses and SSE-KMS uses when a request names none. It defaults to `hangar-default`. Hangar creates it on the first request that needs it: locally, or with a create call to Vault or KES, which the Hangar identity must be allowed to make.

### Local

```toml
[kms]
backend     = "local"
default_key = "hangar-default"
```

The local backend needs the master key. Key material is random, 32 bytes, and stored encrypted under the master key, so every key command needs it configured.

### Vault Transit

Enable the Transit engine in Vault (`vault secrets enable transit`), then point Hangar at it:

```toml
[kms]
backend     = "vault"
default_key = "hangar-default"

[kms.vault]
endpoint  = "https://vault.internal:8200"
mount     = "transit"
namespace = ""            # Vault Enterprise namespace, sent as X-Vault-Namespace
auth      = "token"       # "token" or "approle"
token_env = "VAULT_TOKEN" # environment variable holding the token
ca_file   = "/etc/hangar/vault-ca.pem"
```

With `auth = "approle"`, Hangar logs in with the role id and secret id read from the variables named by `role_id_env` and `secret_id_env` (default `VAULT_ROLE_ID` and `VAULT_SECRET_ID`) on the AppRole mount `approle_mount` (default `approle`). It renews the token before its lease ends and logs in again when renewal is refused or the token was revoked.

Keys created by Hangar are `aes256-gcm96` keys with key derivation on, so Vault binds each data key to its object. Keys created in Vault without derivation also work: Hangar then checks the binding itself.

The token or role needs these Transit paths: `datakey/plaintext/<key>`, `decrypt/<key>` and `keys/<key>` (read) for normal traffic; `keys/<key>` (create), `keys/<key>/rotate`, `rewrap/<key>` and `keys` (list) for the commands below.

### MinIO KES

```toml
[kms]
backend     = "kes"
default_key = "hangar-default"

[kms.kes]
endpoint  = "https://kes.internal:7373"
cert_file = "/etc/hangar/kes-client.crt"
key_file  = "/etc/hangar/kes-client.key"
ca_file   = "/etc/hangar/kes-ca.pem"
```

KES authenticates Hangar by its client certificate. Its policy must allow `/v1/key/generate/*` and `/v1/key/decrypt/*`, plus `/v1/key/create/*`, `/v1/key/describe/*` and `/v1/key/list/*` for the commands below.

### Startup and outages

The server checks the `[kms]` section at startup and refuses to start on an unknown backend, a missing endpoint, an empty secret variable or an unreadable certificate file. It then asks the KMS for the default key and logs a warning if the KMS does not answer; it still starts. While the KMS is unreachable, encrypted reads and writes fail with `503` and nothing is stored unencrypted. The same happens when Vault or KES refuses Hangar's credentials. In both cases the server logs a warning at most every 10 seconds with the backend, the operation, the key and the KMS answer: `kms backend unreachable`, or `kms backend rejected the configured credentials` when the token, AppRole or client certificate is refused.

## Manage keys

The commands below use the admin API. The CLI reads the admin token from `HANGAR_ADMIN_TOKEN` and the server address from `--server` (or `HANGAR_SERVER`, default `http://127.0.0.1:8080`).

### Create a key

```sh
hangar kms key create invoices --description "Invoices bucket" -o json
```

```json
{
  "id": "invoices",
  "description": "Invoices bucket",
  "created_at": 1764400000000,
  "enabled": true,
  "latest_version": 1
}
```

A key id is 1 to 256 characters among letters, digits, `/`, `_` and `-`, and cannot start with `alias/`. With the local backend, leave the id out and Hangar generates a UUID; Vault and KES need an id. Creating an id that already exists answers `409`. Vault and KES do not store the description.

HTTP equivalent:

```sh
curl -X POST -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
     -d '{"id":"invoices","description":"Invoices bucket"}' \
     http://localhost:8080/admin/kms/keys
```

Clients can then name the key in `x-amz-server-side-encryption-aws-kms-key-id` as `invoices`, `alias/invoices` or `arn:aws:kms:<region>:<account>:key/invoices`.

### List and show keys

```sh
hangar kms key list
hangar kms key get invoices
```

`list` prints every key; `get` prints one key with its latest version. With `-o json`, `created_at` is in Unix milliseconds. HTTP equivalents: `GET /admin/kms/keys`, which returns `{"keys": [...]}`, and `GET /admin/kms/keys/<id>`.

### Rotate a key

```sh
hangar kms key rotate invoices
```

Rotation adds a new version to the key. New objects are sealed under it; objects sealed under older versions stay readable, because older versions are kept for decryption. HTTP equivalent: `POST /admin/kms/keys/<id>/rotate`. KES has no rotation API, so the command answers `501` with the KES backend.

To rotate the default key used by SSE-S3, see [Encryption key rotation](/docs/operate/key-rotation/).

### Re-seal stored objects

```sh
hangar kms rewrap start
hangar kms rewrap start --bucket invoices
hangar kms rewrap status
```

`rewrap start` re-seals the data key of every SSE-S3 and SSE-KMS object, including noncurrent versions, under the latest version of its key. Object data is not re-encrypted, so the job is fast and needs no extra space. It runs in the background and survives a restart: an interrupted run continues where it stopped, at the next start or the next `hangar kms rewrap start` with the same `--bucket`.

`rewrap status` prints the job state (`idle`, `running`, `done` or `failed`), the objects scanned, re-sealed and failed, and the last error. When the KMS becomes unreachable, the job stops in `failed` before the object it could not re-seal, and the next `hangar kms rewrap start` with the same `--bucket` continues from there. An object that cannot be re-sealed for another reason is counted in `failed` and the job moves on; a run that ends with failed objects ends in `failed`, and the next `hangar kms rewrap start` starts a new pass over every object. HTTP equivalents: `POST /admin/kms/rewrap` with an optional `{"bucket": "<name>"}`, which answers `202`, and `GET /admin/kms/rewrap`. A second start while a job runs answers `409`. With KES, which has no key versions, it answers `501`.

### Disable and enable a key

```sh
hangar kms key disable invoices
hangar kms key enable invoices
```

While a key is disabled, every write that asks for it and every read of an object encrypted with it fails with `400 KMS.DisabledException`. `HeadObject` still answers. Enabling the key restores access; nothing is lost.

HTTP equivalents: `POST /admin/kms/keys/<id>/disable` and `POST /admin/kms/keys/<id>/enable`. URL-encode an id that contains `/`. An unknown id answers `404`. Vault and KES keys are controlled by the KMS policies, so these two commands answer `501` with those backends.

## Audit

With the [audit log](/docs/operate/audit/) enabled, key creation is recorded as `kms.create`, rotation as `kms.rotate`, enabling and disabling as `kms.enable` and `kms.disable`, and rewrap starts as `kms.rewrap`.

## Limits

- Keys cannot be deleted through Hangar, because objects encrypted with a key need it for as long as they exist. Disable a key you no longer want used.
- Switching `backend` does not move keys. Objects written under one backend need that backend to be read, so pick the backend before you store encrypted data.
- With the local backend, keep the master key unchanged. If you replace it, every KMS key becomes unreadable, and so does every SSE-S3 and SSE-KMS object.
- `rewrap` skips multipart uploads still in progress and objects written before KMS backends were added; copy such an object onto itself to give it a sealed data key. In cluster mode the job runs on the node you start it from, and every node shows its progress; when that node goes down, starting the job on another node resumes it where it stopped.
- In cluster mode, local KMS keys are replicated to every node, so every node must run with the same master key. Rotate a key from one node at a time.

Next: record admin actions, including key changes, with the [Audit log](/docs/operate/audit/).
