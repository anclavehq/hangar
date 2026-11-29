---
title: KMS keys
description: Create, list, enable and disable the named keys that SSE-KMS encrypts objects with.
---

This page shows you how to manage the keys behind [SSE-KMS](/docs/s3/encryption/#sse-kms): create a key per application or tenant, list them, and disable one to block access to everything encrypted with it.

## How keys are kept

Hangar manages SSE-KMS keys itself. It does not connect to AWS KMS or any other external KMS. Each key has an id, an optional description, a creation time and an enabled flag. Key material is random, 32 bytes, and stored encrypted under the [master key](/docs/s3/encryption/#set-the-master-key), so every command on this page needs the master key configured.

The key `hangar-default` is created automatically the first time a request asks for `aws:kms` without naming a key and the bucket default names none. You can also create it yourself.

The commands below use the admin API. The CLI reads the admin token from `HANGAR_ADMIN_TOKEN` and the server address from `--server` (or `HANGAR_SERVER`, default `http://localhost:8080`). Flags go before the key id.

## Create a key

```sh
hangar kms create --description "Invoices bucket" invoices
```

```json
{
  "id": "invoices",
  "description": "Invoices bucket",
  "created_at": 1764400000000,
  "enabled": true
}
```

A key id is 1 to 256 characters among letters, digits, `/`, `_` and `-`, and cannot start with `alias/`. Leave the id out and Hangar generates a UUID. Creating an id that already exists answers `409`.

HTTP equivalent:

```sh
curl -X POST -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
     -d '{"id":"invoices","description":"Invoices bucket"}' \
     http://localhost:8080/admin/kms/keys
```

Clients can then name the key in `x-amz-server-side-encryption-aws-kms-key-id` as `invoices`, `alias/invoices` or `arn:aws:kms:<region>:<account>:key/invoices`.

## List keys

```sh
hangar kms list
```

The output is the list of keys with the same fields as above. `created_at` is in Unix milliseconds. HTTP equivalent: `GET /admin/kms/keys`, which returns `{"keys": [...]}`.

## Disable and enable a key

```sh
hangar kms disable invoices
hangar kms enable invoices
```

While a key is disabled, every write that asks for it and every read of an object encrypted with it fails with `400 KMS.DisabledException`. `HeadObject` still answers. Enabling the key restores access; nothing is lost.

HTTP equivalents: `POST /admin/kms/keys/<id>/disable` and `POST /admin/kms/keys/<id>/enable`. URL-encode an id that contains `/`. An unknown id answers `404`.

## Audit

With the [audit log](/docs/operate/audit/) enabled, key creation is recorded as `kms.create`, and enabling and disabling as `kms.enable` and `kms.disable`.

## Limits

- Keys cannot be deleted, because objects encrypted with a key need it for as long as they exist. Disable a key you no longer want used.
- Key material cannot be rotated. To move objects to another key, copy each object onto itself with the new key id.
- Keep the master key unchanged. If you replace it, every KMS key becomes unreadable, and so does every SSE-KMS object.
- In cluster mode, KMS keys are replicated to every node, so every node must run with the same master key.

Next: record admin actions, including key changes, with the [Audit log](/docs/operate/audit/).
