---
title: Multiple drives and erasure coding
description: Spread chunks over several local drives with erasure coding, so a node keeps its data when a drive dies, and replace a failed drive.
---

This page shows you how to give one Hangar node several drives, what survives the loss of a drive, and how to replace one.

With a single drive, a dead disk loses every object. List two or more drives and Hangar splits each chunk into `k` data shards and `m` parity shards, one per drive: any `k` of them rebuild the chunk, so the node keeps serving its data with up to `m` drives gone. It runs on one machine, needs no cluster, and suits a small box with a few HDDs as well as a server.

## Set up

Mount each disk on its own directory, then list the directories:

```toml
data_directory = "/var/lib/hangar"

[storage]
drives = ["/mnt/disk1", "/mnt/disk2", "/mnt/disk3", "/mnt/disk4"]
parity = 1
```

| Key | Default | Meaning |
|---|---|---|
| `drives` | `[]` | Directories of the drive set, one per physical disk. Two or more form a drive set. |
| `parity` | a quarter of the drives, at least `1` | Parity shards `m` per chunk, between `1` and half the drives. The data shards are `k = drives - parity`. |

The environment takes a comma-separated list: `HANGAR_STORAGE_DRIVES=/mnt/disk1,/mnt/disk2,/mnt/disk3,/mnt/disk4` and `HANGAR_STORAGE_PARITY=1`.

On the first start every drive must be empty. Hangar writes `<drive>/.hangar/format.json` on each one with the drive set id, the drive's own id and its index, then keeps chunks under `<drive>/chunks`. On later starts it recognises each drive by that file, so the order of the list does not matter and a disk mounted on another directory is still found. `data_directory` keeps the metadata store and the secrets.

A single entry in `drives` keeps the single-directory layout and only moves it: chunks go to `<drive>/chunks` instead of `<data_directory>/chunks`, with no erasure coding. The server refuses to start if `<data_directory>/chunks` still holds chunks then; move that directory to the drive first.

Check the drive set with:

```sh
hangar storage status
```

It prints the layout, `data_shards`, `parity_shards`, the `write_quorum`, and for each drive its `index`, `path`, `id`, `state` (`online`, `offline` or `healing`), free and total bytes and the last error.

## Choose the parity

| Drives | Default parity | Data shards | Space used per byte stored | Drives you can lose and still read | Drives you can lose and still write |
|---|---|---|---|---|---|
| 2 | 1 | 1 | 2 | 1 | 0 |
| 3 | 1 | 2 | 1.5 | 1 | 0 |
| 4 | 1 | 3 | 1.33 | 1 | 0 |
| 4 | 2 | 2 | 2 | 2 | 1 |
| 6 | 1 | 5 | 1.2 | 1 | 0 |
| 6 | 2 | 4 | 1.5 | 2 | 1 |
| 8 | 2 | 6 | 1.33 | 2 | 1 |
| 12 | 3 | 9 | 1.33 | 3 | 2 |

Reads survive the loss of any `parity` drives. Writes need one drive more than reading does, so with `parity = 1` every drive must be up to accept uploads. Pick `parity = 2` when uploads must keep working while a drive is out.

## How data is stored

- **Placement.** A rendezvous hash of the chunk id ranks the drives; shard `i` goes to the `i`-th drive of that ranking. Chunks spread evenly and every drive holds a share of every large object.
- **Small chunks.** A chunk under 256 KiB is stored as `parity + 1` whole copies instead of `k + m` shards: one file per copy costs fewer seeks and inodes on spinning disks. It survives the same number of lost drives.
- **Small objects.** Objects up to 128 KiB live in the metadata store in `data_directory`, not on the drives. See [Limits](#limits).
- **Checksums.** Every shard and copy starts with a header holding its geometry, its index, the chunk length and a CRC32C of its content. A shard whose checksum fails is treated as missing.
- **Reads.** Hangar reads the `k` data shards in parallel and returns them without decoding. Only when one is missing or damaged does it read the parity shards and rebuild the chunk.
- **Deduplication.** An identical chunk is still stored once. Checking for it reads the data shards, not a decode. A stored copy that lost shards gets them rewritten by the upload that matches it.

## Write quorum

An upload is acknowledged once `k + 1` shards of every chunk, or `2` copies of a small chunk, are on disk, synced when `sync_writes` is on. Never with only `k`: one more failure would then lose acknowledged data.

Shards that could not be written, because their drive is offline or failed, are recorded in the metadata store before the object is committed. The healer rewrites them as soon as their drive is back.

When fewer than `k + 1` drives can take a write, the upload fails and nothing is committed: the S3 API answers `503 ServiceUnavailable` with `Not enough drives are online to store the object.` A drive set that is up but full answers `507 InsufficientStorage`, as described in [Disk safeguards](/docs/operate/disk-safeguards/).

## Drive failures

A drive goes offline when the device reports an I/O error, when its `.hangar/format.json` disappears (the disk was unmounted or wiped), or after three failed operations in a row. An offline drive is skipped by reads and writes. Every 30 seconds Hangar checks it again: when it answers with its own format, it comes back online and the healer rewrites what it missed.

`/status` lists the drives and a `drives` check that fails while one is not online. The node reports `degraded`, and the unauthenticated `/status` answers `503`, only when fewer than `k + 1` drives can take writes.

## Replace a drive

1. Swap the disk and mount the new, empty one on the same directory. An empty directory works the same way.
2. Run `hangar storage heal start`, or wait up to 30 seconds for the next check.

```sh
hangar storage heal start
hangar storage heal status
```

An empty directory at the path of a missing drive takes its index with a new drive id, and every other drive's format records the change. The new drive is `healing`: it takes new writes at once, and a full heal pass rebuilds its shards from the other drives. It turns `online` once the pass finishes without error. An empty directory found at startup in place of a missing drive is taken the same way.

Hangar never formats a directory that holds files: a non-empty directory without a format is refused. The old disk, if you plug it back in after its replacement, is refused too, since its id is no longer in the set; wipe it to reuse it.

An unmounted mount point is an empty directory. If a disk fails to mount and its mount point is empty, Hangar takes the mount point as a replacement and refills it on the root filesystem. Use `nofail` mounts with care, and check `hangar storage status` after a reboot.

## Heal

The healer runs in the background on a running server:

- Every minute, it rewrites the shards the write path recorded as missing, skipping those whose drive is still offline.
- After a replacement, on `hangar storage heal start`, and once a day, it walks the chunk directories of every drive, without reading data, and rebuilds every missing shard from the others.
- It yields to uploads in progress, and follows `[scrub] rate_bytes_per_sec` as its byte rate limit.

`hangar storage heal status` shows the `phase` (`idle`, `degraded`, `full` or `migrating`), `full_pass_requested`, the start and end of the last full pass, `chunks_checked`, `pieces_repaired`, `chunks_migrated`, `failures`, `degraded_chunks` and `legacy_chunks_remain`.

The heal restores shards that are missing. Damaged shards are found by the [integrity scrub](/docs/operate/scrub/), which reads every shard, rebuilds damaged ones from parity and quarantines a chunk only when too few valid shards are left.

## Move an existing node onto drives

Add `drives` to a node that already stores chunks in `<data_directory>/chunks`, with empty drives, and start it. Existing chunks stay readable where they are, and the healer moves them onto the drive set in the background while every drive is writable: it checks each chunk against its id, writes all of its shards, and deletes the old file only once every shard is on disk. A chunk that fails its check stays in place for the scrub. `legacy_chunks_remain` turns `false` when the old directory holds no chunk any more.

Plan free space on the drives for the whole store plus its parity before you start.

## Back up and restore

`hangar backup create` copies the metadata store, the secrets and, under `drives/<n>/`, the chunks and format of every drive. It refuses to run while a drive is missing: heal first. `hangar backup restore` needs a configuration listing the same number of drives, all without Hangar data, and writes each drive back with its format. See [Backup and restore](/docs/operate/backup-restore/).

## Limits

- **No rebalancing.** The number of drives and the parity are fixed when the drive set is created. Changing either is refused at startup. To grow, back up and restore into a new node, or replace drives one by one with larger ones.
- **Metadata is not mirrored yet.** The metadata store, and with it every object up to 128 KiB, lives in `data_directory` on one disk. Losing that disk loses the node, whatever the drive set holds. Put `data_directory` on a reliable disk, such as a mirrored boot disk, and take [backups](/docs/operate/backup-restore/). Mirroring the metadata onto the drives comes in a later release.
- **Separate disks only.** Several directories on one disk give no protection: list one directory per physical disk.
- **Not with cluster mode.** A cluster node keeps its chunks in `data_directory`; `storage.drives` with `[cluster] enabled = true` is refused.

## Next

Find silent corruption in stored shards: [Integrity scrub](/docs/operate/scrub/).
