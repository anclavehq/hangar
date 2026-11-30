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
parity = 2
```

| Key | Default | Meaning |
|---|---|---|
| `drives` | `[]` | Directories of the drive set, one per physical disk. Two or more form a drive set. |
| `parity` | `1` for 2 or 3 drives, a quarter of the drives but at least `2` from 4 drives | Parity shards `m` per chunk, between `1` and half the drives. The data shards are `k = drives - parity`. |
| `metadata_copies` | `3`, or `2` with two drives | Drives that hold a synchronous copy of the metadata store, between `2` and the number of drives. See [Metadata protection](#metadata-protection). |

The environment takes a comma-separated list: `HANGAR_STORAGE_DRIVES=/mnt/disk1,/mnt/disk2,/mnt/disk3,/mnt/disk4` and `HANGAR_STORAGE_PARITY=2`, and `HANGAR_STORAGE_METADATA_COPIES=3`.

On the first start every drive must be empty, and each must sit on its own disk: a directory on the same filesystem as its parent while the other drives have disks of their own is refused, since it is most likely the mount point of a disk that did not mount. Hangar writes `<drive>/.hangar/format.json` on each one with the drive set id, the drive's own id and its index, then keeps chunks under `<drive>/chunks` and, on the first `metadata_copies` drives, a copy of the metadata store under `<drive>/.hangar/meta`. On later starts it recognises each drive by that file, so the order of the list does not matter and a disk mounted on another directory is still found; a drive unreachable at startup is matched to its own index by that file when it answers again. `data_directory` keeps a copy of the generated secrets and the server's other local files, not the metadata store. A drive cannot sit inside `data_directory`, nor `data_directory` inside a drive: the configuration is refused, keep them side by side.

A single entry in `drives` keeps the single-directory layout and only moves it: chunks go to `<drive>/chunks` instead of `<data_directory>/chunks`, with no erasure coding, and the [disk safeguards](/docs/operate/disk-safeguards/) check that drive. The server refuses to start if `<data_directory>/chunks` still holds chunks then; move that directory to the drive first.

Check the drive set with:

```sh
hangar storage status
```

It prints the layout, `data_shards`, `parity_shards`, the `write_quorum`, for each drive its `index`, `path`, `id`, `state`, free and total bytes and the last error, and under `metadata` the state of every metadata copy. A drive is `online`, `offline` (it fails or is gone), `missing` (an empty directory stands where it was, see [Replace a drive](#replace-a-drive)) or `healing` (a replacement being refilled).

## Choose the parity

| Drives | Parity | Data shards | Space used per byte stored | Drives you can lose and still read | Drives you can lose and still write |
|---|---|---|---|---|---|
| 2 | 1 (default) | 1 | 2 | 1 | 0 |
| 3 | 1 (default) | 2 | 1.5 | 1 | 0 |
| 4 | 2 (default) | 2 | 2 | 2 | 1 |
| 4 | 1 | 3 | 1.33 | 1 | 0 |
| 6 | 2 (default) | 4 | 1.5 | 2 | 1 |
| 8 | 2 (default) | 6 | 1.33 | 2 | 1 |
| 12 | 3 (default) | 9 | 1.33 | 3 | 2 |
| 16 | 4 (default) | 12 | 1.33 | 4 | 3 |

Reads survive the loss of any `parity` drives. Writes need `k + 1` drives, one more than reading does, so they survive the loss of `parity - 1` drives. With `parity = 1` every drive must be up to accept uploads: from 4 drives up the server logs a warning at startup for that setting, and `hangar config check` reports it. Lower the parity only to gain space when you can accept that one dead drive stops uploads until it is replaced.

## How data is stored

- **Placement.** A rendezvous hash of the chunk id ranks the drives; shard `i` goes to the `i`-th drive of that ranking. Chunks spread evenly and every drive holds a share of every large object.
- **Small chunks.** A chunk under 256 KiB is stored as `parity + 1` whole copies instead of `k + m` shards: one file per copy costs fewer seeks and inodes on spinning disks. It survives the same number of lost drives.
- **Small objects.** Objects up to 128 KiB live in the metadata store, so they have `metadata_copies` full copies instead of shards. See [Metadata protection](#metadata-protection).
- **Checksums.** Every shard and copy starts with a header holding its geometry, its index, the chunk length and a CRC32C of its content. A shard whose checksum fails is treated as missing.
- **Reads.** Hangar reads the `k` data shards in parallel and returns them without decoding. Only when one is missing or damaged does it read the parity shards and rebuild the chunk.
- **Deduplication.** An identical chunk is still stored once. Checking for it reads the data shards, not a decode. A stored copy that lost shards, or holds shards whose checksum fails, gets them rewritten from what it stores by the upload that matches it.

## Write quorum

An upload is acknowledged once `k + 1` shards of every chunk, or `2` copies of a small chunk, are on disk, synced when `sync_writes` is on. Never with only `k`: one more failure would then lose acknowledged data.

Shards that could not be written, because their drive is offline or failed, are recorded in the metadata store before the object is committed. The healer rewrites them as soon as their drive is back.

When fewer than `k + 1` drives can take a write, the upload fails and nothing is committed: the S3 API answers `503 ServiceUnavailable` with `Not enough drives are online to store the object.` A drive set that is up but full answers `507 InsufficientStorage`, as described in [Disk safeguards](/docs/operate/disk-safeguards/).

## Metadata protection

The metadata store holds the buckets, the object records, every object up to 128 KiB, the access keys, the SSE keyring and KMS keys, the event outbox and the replication state. On a drive set it lives on the drives: each of the first `metadata_copies` drives by index holds a full copy in `<drive>/.hangar/meta`.

- **Writes.** Every metadata write goes to all copies in parallel, synced when `sync_writes` is on, and is acknowledged only once every copy in the mirror holds it. Concurrent writes are grouped into one batch, so every copy receives the same batches in the same order, each with a sequence number.
- **Reads.** Reads use one copy, the lowest-index copy in the mirror, the `primary`. Since every copy holds a write before it is acknowledged, a read sees every acknowledged write.
- **A copy fails.** A copy that fails a write or a key lookup, whose drive goes offline, or whose directory disappears leaves the mirror at once, checked every second, and writes go on with the others. It shows `stale` under `metadata` in `hangar storage status`, the `metadata` check of `/status` fails, and `hangar_metadata_copy_online` drops to `0`. When no copy is left, writes fail with `503`, `ServiceUnavailable` on the S3 API and `MetadataUnavailable` on the admin API, and nothing is acknowledged.
- **Up-to-date copies.** Each time a copy leaves or joins the mirror, Hangar records the up-to-date copies in `<drive>/.hangar/meta-state.json` on every drive. A copy that missed writes is never used to rebuild the others: when only such copies are reachable at startup, the server refuses to start instead of rolling the metadata back. Bring back a drive that held an up-to-date copy.
- **Rebuild while running.** When the drive of a stale copy is writable again, or after `hangar storage drive replace`, Hangar checkpoints the primary onto that drive, replays the writes committed meanwhile and puts the copy back in the mirror. Writes do not stop. A rebuild that falls more than 64 MiB of writes behind starts over.
- **Rebuild at startup.** Every reachable copy behind the most recent up-to-date one, for instance after a crash between the parallel writes, is rebuilt before the server answers requests. A copy that cannot be opened is rebuilt too; a copy that belongs to another drive set stops the startup.
- **Atomic rebuilds.** A rebuild writes into a temporary directory next to the copy and renames it into place, so a crash leaves the old copy or the complete new one.

| Lost | Result |
|---|---|
| Up to `metadata_copies - 1` drives that hold a copy | Nothing. Reads and writes go on; the copies are rebuilt when their drives come back or are replaced. |
| Drives that hold no copy | The metadata is not affected. |
| Every drive that holds a copy | The metadata store is lost: restore a [backup](/docs/operate/backup-restore/). |
| `data_directory` | Nothing: the metadata is on the drives, and the generated secrets are written back from the drives at the next start. |

The node as a whole keeps all its data with up to the smaller of `parity` and `metadata_copies - 1` drives lost: any 2 of 4 drives with the defaults. A drive wiped while the server runs keeps taking writes into deleted files until the next check notices it, at most a second later: writes in that window have one copy less.

Copies stay on the first drives by index. When one of them dies, its copy is rebuilt on the replacement, at the same index, rather than moved to another drive: the placement never needs a record of its own and a restart or a backup finds the copies at once.

The generated admin token and master key, when Hangar generated them, are written to `<drive>/.hangar/secrets` on every drive (directory `0700`, files `0600`) and to `<data_directory>/secrets`, where the CLI on the server host finds the token. They are read from the first drive that holds them, and every missing copy, on a drive or in `data_directory`, is written back at startup and onto a replacement drive. Copies that differ stop the startup.

## Drive failures

A drive goes offline when the device reports an I/O error, when its `.hangar/format.json` disappears (the disk was unmounted or wiped), or after three failed operations in a row. An offline drive is skipped by reads and writes. Every 30 seconds Hangar checks it again: when it answers with its own format, it comes back online and the healer rewrites what it missed.

`/status` lists the drives, a `drives` check that fails while one is not online, and a `metadata` check that fails while a metadata copy is out of the mirror. The node reports `degraded`, and the unauthenticated `/status` answers `503`, only when fewer than `k + 1` drives can take writes.

## Replace a drive

Hangar never takes an empty directory into the drive set on its own. When it finds one where a member is missing, at startup or on its 30-second check, it reports that drive `missing`: reads rebuild its shards from the others, writes follow the quorum rule without it, and the healer leaves it alone. This protects you from a disk that failed to mount: its mount point is an empty directory on the system disk, and refilling it there would fill the system disk.

To replace a failed drive:

1. Swap the disk and mount the new, empty one on the drive's path. Check with `hangar storage status` that the drive shows `missing`.
2. Tell Hangar to take it:

```sh
hangar storage drive replace /mnt/disk2
hangar storage heal status
```

The command asks for confirmation; pass `--yes` in a script. Hangar formats the directory with the missing drive's index and a new drive id, and records the change on every other drive. The drive turns `healing`: it takes new writes at once, and a full heal pass rebuilds its shards from the other drives. If the drive held a metadata copy, that copy is rebuilt within seconds, while writes go on. It turns `online` once the pass finishes without error. The pending refill is recorded on the drives: after a restart, or when the drive drops offline and comes back during the refill, it is `healing` again and the refill resumes.

The replace is refused when:

- the path is not one of the drives in `[storage] drives` (`DriveNotFound`);
- that drive is online or already healing, or the directory still carries the drive's own format, in which case it comes back online by itself (`DriveNotMissing`);
- the directory holds files, or a drive of another set (`DriveNotEmpty`);
- the directory is on the same filesystem as its parent while the other drives each have a disk of their own: the disk is not mounted (`DriveNotMounted`).

The old disk, if you plug it back in after its replacement, is refused at startup since its id is no longer in the set; wipe it to reuse it.

## Heal

The healer runs in the background on a running server:

- Every minute, it rewrites the shards the write path recorded as missing, skipping those whose drive is still offline.
- After `hangar storage drive replace`, on `hangar storage heal start`, and once a day, counted across restarts, it walks the chunk directories of every drive, without reading data, and rebuilds every missing shard from the others.
- It yields to uploads in progress, and follows `[scrub] rate_bytes_per_sec` as its byte rate limit.

`hangar storage heal status` shows the `phase` (`idle`, `degraded`, `full` or `migrating`), `full_pass_requested`, the start and end of the last full pass, `chunks_checked`, `pieces_repaired`, `chunks_migrated`, `failures`, `degraded_chunks` and `legacy_chunks_remain`.

The heal restores shards that are missing. Damaged shards are found by the [integrity scrub](/docs/operate/scrub/), which reads every shard, rebuilds damaged ones from parity and quarantines a chunk only when too few valid shards are left, even counting those on offline drives.

## Move an existing node onto drives

Add `drives` to a node that already stores chunks in `<data_directory>/chunks`, with empty drives, and start it. Existing chunks stay readable where they are, and the healer moves them onto the drive set in the background while every drive is writable: it checks each chunk against its id, writes all of its shards, and deletes the old file only once every shard is on disk. A chunk that fails its check stays in place for the scrub. `legacy_chunks_remain` turns `false` when the old directory holds no chunk any more.

Plan free space on the drives for the whole store plus its parity before you start.

The metadata store moves at the first start with `drives`: Hangar copies `<data_directory>/store` onto every metadata copy, checks that all of them hold the same sequence, then renames the old store `store.migrated-<UTC date and time>` and logs it. Delete it once the server runs well. Generated secrets in `<data_directory>/secrets` are copied to every drive and stay in place. The server refuses to start when `<data_directory>/store` was never migrated while the drives already hold metadata copies: move one of them away.

## Back up and restore

`hangar backup create` copies the metadata store once, from the most recent metadata copy, the secrets and, under `drives/<n>/`, the chunks and format of every drive. It refuses to run while a drive is missing: heal first. `hangar backup restore` needs a configuration listing the same number of drives, all without Hangar data, and writes each drive back with its format, the metadata store to every metadata copy and the secrets to every drive. See [Backup and restore](/docs/operate/backup-restore/).

## Limits

- **No rebalancing.** The number of drives and the parity are fixed when the drive set is created. Changing either is refused at startup. To grow, back up and restore into a new node, or replace drives one by one with larger ones.
- **Synchronous metadata.** A metadata write waits for the slowest copy, so a slow drive among the first `metadata_copies` slows every upload. Copies are never re-placed: a lost copy comes back only with its drive or its replacement.
- **Up-to-date record on reachable drives only.** The record of up-to-date copies is written to the drives that are reachable at that moment. A copy whose drive was unreachable when it left the mirror is still trusted by its own old record if, at a later restart, it comes back while every drive holding a newer record is unreachable.
- **Separate disks only.** Several directories on one disk give no protection: list one directory per physical disk.
- **Not with cluster mode.** A cluster node keeps its chunks in `data_directory`; `storage.drives` with `[cluster] enabled = true` is refused.

## Next

Find silent corruption in stored shards: [Integrity scrub](/docs/operate/scrub/).
