---
title: Integrity scrub
description: Verify every stored chunk against its checksum, quarantine corrupt ones and report missing data.
---

This page shows you how to check stored data for silent corruption, on demand or on a schedule, and how to read the report.

Bit rot, a half-written file after a crash or a stray `rm` in the data directory can break a future download without any error at write time. The scrub reads every stored chunk, verifies it against its checksum, moves corrupt chunks to quarantine, and lists objects whose data is missing.

## Run once

Stop the server first: the scrub opens the metadata store, which accepts one process at a time. When `data_directory` holds no database, the command fails and creates nothing.

```sh
hangar scrub run -c config.toml
hangar scrub run -c config.toml --dry-run
hangar scrub run -c config.toml --rate 52428800
```

| Flag | Default | Meaning |
|---|---|---|
| `-c`, `--config` | `config.toml` | Optional configuration file, read like the server reads it. Never written. |
| `--dry-run` | off | Report corrupt chunks without moving them to quarantine. |
| `--rate` | `0` | Maximum bytes per second to read. `0` means unlimited. The example above caps it at 50 MiB/s. |

The command prints a report, here with `-o json`:

```json
{
  "TotalChunks": 12483,
  "BytesScanned": 9842710334,
  "Corrupted": 0,
  "Quarantined": 0,
  "Repaired": 0,
  "MissingFiles": 0,
  "DanglingRefs": 0,
  "ShardsSkipped": 0,
  "StartedAt": "2026-11-29T10:30:00Z",
  "Duration": 324012987654
}
```

| Field | Meaning |
|---|---|
| `TotalChunks` | Chunks checked. |
| `BytesScanned` | Bytes read from disk. |
| `Corrupted` | Chunks whose content no longer matches their checksum. |
| `Quarantined` | Corrupt chunks moved to quarantine. Stays `0` with `--dry-run`. |
| `Repaired` | Damaged chunks of a [drive set](/docs/operate/drives/) rebuilt from their other shards. Stays `0` with `--dry-run`. |
| `MissingFiles` | Chunks referenced by an object but absent from disk. |
| `DanglingRefs` | Object references that are malformed. |
| `ShardsSkipped` | Erasure-coded shards skipped. In cluster mode, check those with [deep-scrub](/docs/cluster/operations/#check-erasure-coded-data). |
| `Duration` | Run time in nanoseconds. |

Chunks that an upload in progress is writing are skipped.

## Drive sets

On a node with [several drives](/docs/operate/drives/), the scrub reads every shard of every chunk and checks both its own checksum and the rebuilt chunk. A chunk with a missing or damaged shard counts as `Corrupted`; when enough valid shards are left, the scrub rewrites the bad ones in place and counts the chunk as `Repaired`. Only a chunk with fewer than `k` valid shards is quarantined. Shards on an offline drive are left to the healer, and a chunk that might still be whole once that drive returns is not judged: the scrub skips it and checks it on a later run.

## Quarantine

A corrupt chunk is moved, not deleted, into a `.corrupted` directory under the chunks directory: `<data_directory>/chunks/.corrupted`, or `<drive>/chunks/.corrupted` on each drive of a drive set. Objects that use it fail to download until you restore it. Recover the data from a [backup](/docs/operate/backup-restore/), then delete the quarantine directory once you no longer need its content.

## Run on a schedule

The server can run the scrub itself:

```toml
[scrub]
interval           = "168h"
rate_bytes_per_sec = 0
```

| Key | Default | Meaning |
|---|---|---|
| `interval` | `"0s"` | Time between runs, at least `"1m"`. `"0s"` turns the scheduled scrub off. |
| `rate_bytes_per_sec` | `0` | Read throttle. `0` means unlimited. |

The first run happens one interval after the server starts, not at startup. Scheduled runs always quarantine. A shutdown interrupts a run in progress.

When [metrics](/docs/operate/metrics/) are on, each scheduled run updates the `hangar_scrub_*` series. A `hangar scrub run` from the CLI runs in its own process, so it does not show up in the server's metrics.

## When to scrub

- After a hardware event: controller swap, disk migration, power loss.
- After a restore, to confirm the backup came back intact.
- On a slow cadence, weekly or monthly, to catch silent bit rot.

The scrub reads every byte of every chunk, which is expensive on a large store. Throttle it with `--rate` or `rate_bytes_per_sec` on shared hardware.

## Limits

- The CLI scrub needs the server stopped. Only the scheduled scrub runs while the server serves traffic.
- The scheduled scrub pauses while uploads are in progress, so under constant write load it can take much longer than the read throughput suggests.
- In cluster mode, the scheduled scrub runs on one node only, the active node with the lowest id, and checks the chunks stored on that node. It skips erasure-coded shards. Run `hangar scrub run` on each stopped node, or [deep-scrub](/docs/cluster/operations/#check-erasure-coded-data) for erasure-coded data, to cover the rest.

## Next

Keep the data filesystem from filling up: [Disk safeguards](/docs/operate/disk-safeguards/).
