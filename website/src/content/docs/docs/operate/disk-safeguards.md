---
title: Disk safeguards
description: Refuse uploads before the data filesystem fills up or the node outgrows its quota.
---

This page shows you how to make Hangar refuse uploads before the data filesystem runs out of space, and how to watch free space before that happens.

A full disk is hard to recover from: the metadata store cannot flush, every write blocks behind it, deletes included, and the server stops accepting uploads until you free space outside Hangar. The safeguards refuse new data early enough to avoid that state.

## Configure

```toml
[storage]
min_free_bytes = 5368709120
min_free_pct   = 5
node_max_bytes = 0
```

| Key | Default | Meaning |
|---|---|---|
| `min_free_bytes` | `0` | Bytes that must stay free on the filesystem holding `data_directory`. The example keeps 5 GiB. |
| `min_free_pct` | `0` | Percentage of that filesystem that must stay free, from `0` to `100`. |
| `node_max_bytes` | `0` | Cap on the total size of `data_directory`. `0` means no cap. |

`0` turns a check off. You can combine all three: an upload is refused as soon as one of them would be violated.

A built-in reserve applies even with every key at `0`: 5% of the filesystem, capped at 1 GiB, always stays free. `min_free_bytes` can raise that floor but never lower it.

## What is checked

Hangar checks the safeguards when an upload or copy starts, using its declared size plus the uploads already in progress, and again while the body streams in. It applies to object uploads, multipart part uploads, CopyObject and UploadPartCopy.

- **`min_free_bytes`**: free space after the write must stay at or above the larger of this value and the built-in reserve.
- **`min_free_pct`**: free space after the write must stay at or above this share of the filesystem.
- **`node_max_bytes`**: the size of `data_directory` after the write must stay at or below this value. Hangar measures the directory in the background, at most once an hour, and adds and subtracts the bytes it writes and deletes in between. Until the first measurement finishes after startup, this check lets uploads through.

On a node with a [drive set](/docs/operate/drives/), `min_free_bytes` and `min_free_pct` apply to each drive, against its share of the write: the write plus its parity, spread over every drive. The upload goes through when at least `k + 1` drives have room. The built-in reserve applies to the filesystem of `data_directory` and to each drive that holds a [metadata copy](/docs/operate/drives/#metadata-protection): an upload whose share would eat into the reserve of one of those drives is refused, so the metadata copies never run out of space. `node_max_bytes` caps the data directory and the drives together, parity included. With a single entry in `[storage] drives`, `min_free_bytes` and `min_free_pct` also apply to that drive, an upload is refused with `503` while it is gone, and `node_max_bytes` counts it with the data directory.

When a check fails, the S3 API answers `507 InsufficientStorage`. When drives are missing rather than full, so that fewer than `k + 1` drives answer, it answers `503 ServiceUnavailable` instead. Data already written for the refused upload is released and reclaimed by the next garbage collection.

## Which one to use

- `min_free_bytes` suits small disks, where a percentage leaves too little room.
- `min_free_pct` suits large disks, where a fixed floor would be negligible.
- `node_max_bytes` suits a filesystem shared with other services: Hangar stops growing at its own quota instead of starving its neighbours.

## Watch free space

With [metrics](/docs/operate/metrics/) on, the server samples the disk every 30 seconds:

| Metric | Meaning |
|---|---|
| `hangar_disk_free_bytes` | Free bytes on the data filesystem. |
| `hangar_disk_total_bytes` | Size of the data filesystem. |
| `hangar_disk_node_used_bytes` | Size of `data_directory`. Reported only when `node_max_bytes` is set; `0` otherwise. |
| `hangar_disk_node_max_bytes` | Configured `node_max_bytes`. |

Alert on them so you act before the safeguard starts refusing uploads. The safeguards themselves work whether metrics are on or not.

## Limits

- In cluster mode, each node checks its own filesystem when it accepts an upload. Peers that receive chunks or shards from it do not run these checks, so watch the disk metrics of every node.
- In cluster mode, garbage collection does not reclaim space, so refused or deleted data stays on disk. See [Cluster limits](/docs/cluster/overview/#limits).

## Next

Rotate encryption keys: [Encryption key rotation](/docs/operate/key-rotation/).
