---
title: Introduction
description: What Hangar is, what it gives you, and when to pick something else.
---

This page tells you what Hangar does and whether it fits your setup, so you can decide before you install it.

Hangar is a self-hosted object storage server that ships as a single binary and a Docker image. It speaks the S3 API, so `aws`, `rclone`, `mc`, `boto3` and the other AWS SDKs work against it unchanged. It also has a small native HTTP API for scripts and an admin API for buckets and credentials.

## What you get

- **An S3 endpoint** with SigV4 authentication, multipart uploads, versioning, Object Lock, lifecycle rules, CORS, tagging, presigned URLs, browser POST uploads and webhook event notifications. See [S3 compatibility](/docs/reference/s3-compatibility/) for the full list.
- **Deduplication.** Identical data is stored once, so uploading the same content twice does not cost twice the disk.
- **Compression** of stored data, on by default.
- **Encryption at rest** with a server-held key (SSE-S3), named keys from the built-in KMS, HashiCorp Vault Transit or MinIO KES (SSE-KMS) or a key the client sends with each request (SSE-C). See [Encryption](/docs/s3/encryption/).
- **Integrity checks** through a [scrub](/docs/operate/scrub/) that finds corrupted data, on demand or on a schedule.
- **Operations tooling** in the same binary: backups, an audit log, Prometheus metrics, disk safeguards and bucket quotas.
- **No external dependency.** Metadata lives in an embedded database inside the data directory. There is no separate database or cache to run.

## Two APIs on one storage

| API | Default port | Authentication | Use it for |
|---|---|---|---|
| S3 | `9000`, off until `[s3] enabled = true` | SigV4 with an S3 key | Applications, SDKs, backup tools |
| Native HTTP and admin | `8080` | Bucket tokens for objects, the admin token for `/admin/*` | Scripts, the `hangar` CLI, managing buckets and keys |

Both APIs see the same buckets and the same objects. [Tokens and S3 keys](/docs/configure/access/) explains each kind of credential.

## When Hangar fits

- You need an S3 endpoint for your own apps, a homelab or a small production service.
- You run a single node and protect it with disk redundancy (RAID, ZFS) and [backups](/docs/operate/backup-restore/).
- You store data with a lot of repetition, such as backups, VM images or build artifacts, and want deduplication without extra tooling.

## When to pick something else

- You need multi-node durability for production data today. [Cluster mode](/docs/cluster/overview/) is Beta.
- You need SSE-KMS backed by AWS KMS, S3 bucket replication or ACLs. Hangar does not implement them; its SSE-KMS keys live in the built-in KMS, Vault Transit or MinIO KES.
- You need users, groups or IAM-style policies. Access is controlled by S3 keys and bucket tokens with a fixed set of permissions.
- You need a web console. Hangar is managed through the `hangar` CLI and the admin API.

Check [S3 compatibility](/docs/reference/s3-compatibility/) for the exact list of supported operations.

## Status

Hangar is pre-1.0. A single node is the supported setup. Read the [changelog](/docs/project/changelog/) before you upgrade between releases.

## Next

Run it: [Quickstart](/docs/start/quickstart/).
