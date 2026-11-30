---
title: Encryption key rotation
description: Rotate the KMS default key behind SSE-S3 so new objects use a fresh key version while existing objects stay readable.
---

This page shows you how to rotate the key behind SSE-S3: new objects are sealed under a fresh key version, objects already stored keep working, and you can re-seal them under the new version when you want.

## How keys are kept

SSE-S3 objects are encrypted with per-object data keys sealed by the KMS default key: `hangar-default`, or the key set in [`[kms] default_key`](/docs/configure/configuration/#kms). Rotating SSE-S3 adds a version to that key. Older versions stay available for decryption, so nothing stored needs to change.

Objects written by Hangar versions before KMS backends were added use the SSE-S3 keyring instead. The keyring still decrypts them and is never written to again; its first entry, `default`, is the [master key](/docs/s3/encryption/#set-the-master-key).

The commands below use the admin API. The CLI reads the admin token from `HANGAR_ADMIN_TOKEN` and the server address from `--server` (or `HANGAR_SERVER`, default `http://127.0.0.1:8080`).

## Show the keys

```sh
hangar kms key get hangar-default
```

It shows the KMS key SSE-S3 seals new objects with: its id, whether it is enabled, its latest version, when it was created and its description. If you set `[kms] default_key`, pass that key id instead.

The legacy keyring entries that decrypt older objects are listed by the admin API only:

```sh
curl -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
     http://localhost:8080/admin/sse/keys
```

```json
{
  "default_key": {
    "id": "hangar-default",
    "description": "Default key created on first aws:kms request",
    "created_at": 1764400000000,
    "enabled": true,
    "latest_version": 2
  },
  "keys": [
    { "id": "default", "created_at": 1715000000000 }
  ]
}
```

`default_key` is the KMS key SSE-S3 seals new objects with. `keys` lists the legacy keyring entries. `created_at` is in Unix milliseconds.

## Rotate

```sh
hangar kms key rotate hangar-default
```

The output shows the key with its new latest version.

Hangar adds a version to the default key. Every SSE-S3 write after that, including multipart uploads started after the rotation, is sealed under the new version. Uploads started before it finish under the version they started with.

HTTP equivalent: `POST /admin/kms/keys/hangar-default/rotate`, or `POST /admin/sse/keys/rotate` for the default key. With the KES backend, which has no rotation, it answers `501`.

## Re-seal existing objects

Rotation does not touch stored objects. To seal every stored data key under the latest version without re-encrypting any data, run the rewrap job:

```sh
hangar kms rewrap start
hangar kms rewrap status
```

See [Re-seal stored objects](/docs/operate/kms-keys/#re-seal-stored-objects). Objects still encrypted under the legacy keyring are not covered by rewrap. To move one of them to the default key, copy it onto itself with SSE-S3:

```sh
aws --endpoint-url http://localhost:9000 \
    s3api copy-object --bucket photos --key file.bin \
    --copy-source photos/file.bin \
    --server-side-encryption AES256
```

The copy rewrites the whole object, so it costs as much as a new upload. Leave out `--server-side-encryption` and the copy follows the bucket default encryption, or is stored unencrypted if the bucket has none. On a versioned bucket the copy is a new version; older versions stay under the old key.

SSE-C objects do not use the KMS. To change their key, read each object with the old key and write it back with the new one.

## Audit

With the [audit log](/docs/operate/audit/) enabled, each rotation is recorded as `kms.rotate`, or `sse.rotate` when it goes through `POST /admin/sse/keys/rotate`.

## Limits

- Key versions cannot be removed, because objects sealed under a version need it for as long as they exist.
- With the local backend, keep the master key unchanged. If you replace it, every key version becomes unreadable, and so does every SSE-S3 object, including those under the legacy keyring.
- In cluster mode the local keys are replicated to every node, so every node must run with the same master key. Rotate from one node at a time.

Next: record admin actions, including key rotations, with the [Audit log](/docs/operate/audit/).
