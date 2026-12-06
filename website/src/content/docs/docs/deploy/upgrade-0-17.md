---
title: Upgrading to 0.17
description: Move a Hangar 0.16 server to 0.17 - removed configuration names and commands, ambiguous S3 requests now refused, and what a downgrade keeps.
---

This page takes a server running 0.16 to 0.17. Version 0.17 removes the configuration names and commands that 0.16 still accepted with a warning, and refuses a kind of S3 request no client sends. Everything else is additive: users, groups, roles and STS are off until you create them or set `[sts] enabled = true`. The full list of changes is in the [changelog](/docs/project/changelog/#v0170-2026-12-06).

If your 0.16 server starts without a deprecation warning and your scripts print no deprecation notice, the only change left is the [S3 request check](#what-changes-for-s3-clients), which standard clients never hit: replace the binary or the image and restart.

## Before you upgrade

### Check the configuration

Run the 0.17 binary against your file and environment, with the 0.16 server still running:

```bash
hangar config check -c /etc/hangar/config.toml
```

It exits `1` and names the replacement of every removed key, as in `key "cluster.listen" was removed: use "cluster.bind_addr"`. A 0.17 server refuses to start on the same file, so fix these first.

| Removed | Use |
|---|---|
| `[garbage_collection] interval_hours = 24` | `[gc] interval = "24h"` |
| `[scrub] interval_hours = 168` | `[scrub] interval = "168h"` |
| `[lifecycle] interval_hours = 24` | `[lifecycle] interval = "24h"` |
| `[rate_limit] window_sec = 60` | `[rate_limit] window = "1m"` |
| `[security] master_key_b64` | `[security] master_key` |
| `[cluster] listen` | `[cluster] bind_addr` |
| `[cluster] heartbeat_ms = 500` | `[cluster] heartbeat = "500ms"` |

The new keys take a duration with its unit: `interval = "24h"`, not `24`. A file written by 0.15 sets several of the removed names: replace it with the keys you changed, or start from `hangar config init`.

### Update scripts

These commands are removed and fail with a usage error (exit code `2`):

| Removed | Use |
|---|---|
| `hangar s3keys create\|list\|update\|delete` | `hangar access-key create\|list\|update\|delete` |
| `hangar sse list` | `hangar kms key get hangar-default` |
| `hangar sse rotate` | `hangar kms key rotate hangar-default` |
| `hangar kms create\|list\|show\|rotate\|enable\|disable` | `hangar kms key create\|list\|get\|rotate\|enable\|disable` |
| `hangar kms rewrap` | `hangar kms rewrap start`, then `hangar kms rewrap status` |
| `hangar bucket remote add\|list\|remove` | `hangar replication target add\|list\|delete` |
| `hangar bucket replication set\|get\|delete\|resync\|status` | `hangar replication rule set\|get\|delete`, `hangar replication resync\|status` |
| `hangar bucket lifecycle run` | `hangar lifecycle run start`, then `hangar lifecycle run status` |
| `hangar bucket object-lock enable <bucket>` | `hangar bucket object-lock set <bucket>` |
| `hangar cluster layout show` | `hangar cluster layout get` |
| `hangar cluster init --listen <addr>` | `hangar cluster init --bind-addr <addr>` |

Replace `hangar-default` with the id in `[kms] default_key` if you set one. `access-key update` keeps what you do not pass, where the removed `s3keys update` gave the key every bucket when `--bucket` was left out.

## What changes for S3 clients

A request that names two subresources, such as `PUT /bucket/key?tagging&retention`, or that carries an empty `uploadId`, `versionId` or `partNumber`, is refused with `400 InvalidRequest` or `400 InvalidArgument`. Before 0.17, such a request could be checked against one action by a bucket policy and run as another. S3 SDKs and tools never send one; if a custom client does, it was relying on that confusion.

## Downgrade to 0.16

0.17 changes no format of existing data: it only adds records for users, groups, policies, roles and sessions. A 0.16 binary can run on the data directory again, with these limits:

- The configuration must use names 0.16 reads. The new names already work in 0.16, so a file fixed for 0.17 is fine.
- 0.16 ignores users, groups, roles and identity policies. An access key created for a user has no permissions of its own, so under 0.16 it can do only what bucket policies grant its access key ID.
- STS session credentials stop working.
- Upgrading again to 0.17 brings users, groups, roles and their keys back as they were, as long as you did not edit those keys under 0.16.

Next: [Changelog](/docs/project/changelog/).
