---
title: Encryption key rotation
description: Switch new SSE-S3 objects to a fresh key while existing objects stay readable under the key they were written with.
---

This page shows you how to rotate the SSE-S3 key: new objects get a fresh key, and objects already stored keep working without any migration.

## How keys are kept

Hangar keeps a keyring of SSE-S3 keys. Exactly one key is active and encrypts new objects. Every object records the id of the key it was written with, so old keys keep decrypting their objects after a rotation.

On startup, the [master key](/docs/s3/encryption/#set-the-master-key) is stored in the ring as the key with id `default`, which becomes active if no key is active yet. Keys created by rotation are random 32-byte keys, stored encrypted under the master key. Rotation therefore needs the master key to be configured.

The commands below use the admin API. The CLI reads the admin token from `HANGAR_ADMIN_TOKEN` and the server address from `--server` (or `HANGAR_SERVER`, default `http://localhost:8080`).

## List keys

```sh
hangar sse list
```

```json
{
  "keys": [
    { "id": "default", "created_at": 1715000000000, "active": false },
    { "id": "k-3f2a8c1d9e07-1715817600", "created_at": 1715817600000, "active": true }
  ]
}
```

`created_at` is in Unix milliseconds. The HTTP equivalent is:

```sh
curl -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
     http://localhost:8080/admin/sse/keys
```

## Rotate

```sh
hangar sse rotate
```

```json
{ "active_key_id": "k-3f2a8c1d9e07-1715817600" }
```

Hangar generates a new key, adds it to the ring and makes it active. Every SSE-S3 write after that, including multipart uploads started after the rotation, uses the new key. Uploads started before it finish under the key they started with.

HTTP equivalent: `POST /admin/sse/keys/rotate`.

## Activate an existing key

```sh
hangar sse activate default
```

This makes an existing key the active one again, for example after a rotation you did not mean to make. An unknown id answers `400` with `sse key not found`.

HTTP equivalent: `PUT /admin/sse/keys/<id>/activate`.

## Re-encrypt existing objects

Rotation does not touch stored objects. To move an object to the active key, copy it onto itself with SSE-S3:

```sh
aws --endpoint-url http://localhost:9000 \
    s3api copy-object --bucket photos --key file.bin \
    --copy-source photos/file.bin \
    --server-side-encryption AES256
```

The copy rewrites the whole object, so it costs as much as a new upload. Leave out `--server-side-encryption` and the copy follows the bucket default encryption, or is stored unencrypted if the bucket has none. On a versioned bucket the copy is a new version; older versions stay under the old key.

SSE-C objects are not part of the keyring. To change their key, read each object with the old key and write it back with the new one.

## Audit

With the [audit log](/docs/operate/audit/) enabled, each rotation is recorded as `sse.rotate` and each activation as `sse.activate`.

## Limits

- Keys cannot be removed from the ring. There is no delete endpoint, because objects written with a key need it for as long as they exist.
- Keep the master key unchanged. If you replace it, objects written under the previous `default` key become unreadable, and so do all keys created by rotation, since they are stored encrypted under the master key.
- In cluster mode the keyring is replicated to every node, so every node must run with the same master key. Other nodes start using a newly active key within a few seconds.

Next: record admin actions, including key rotations, with the [Audit log](/docs/operate/audit/).
