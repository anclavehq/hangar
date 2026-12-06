---
title: Backup and restore
description: Take a consistent backup of a Hangar data directory or of a running cluster, and restore it.
---

This page shows you how to take a consistent backup of a stopped server or of a running cluster, restore it into an empty data directory, and what the backup leaves out.

## Create a backup

Stop the server first. The backup opens the metadata store itself, and the store accepts one process at a time: with the server running, `backup create` fails.

```sh
hangar backup create /backups/2026-11-29 -c config.toml
```

| Flag | Default | Meaning |
|---|---|---|
| `-c`, `--config` | `config.toml` | Optional configuration file. The backup reads `data_directory` from it, or from `HANGAR_DATA_DIRECTORY`. |
| `<dir>` | required | Destination directory. It must not exist yet. |

The command copies the metadata store and every stored object into the destination, then writes `manifest.json` last. A directory without a manifest is an incomplete backup. When it finishes, it prints the manifest, here with `-o json`:

```json
{
  "version": 2,
  "created_at": "2026-11-29T10:23:00Z",
  "store_bytes": 12453421,
  "chunk_bytes": 9842710334,
  "chunk_files": 12483
}
```

On a node with a [drive set](/docs/operate/drives/), the backup also copies the chunks and the format of every drive under `drives/<n>/`, and the manifest gets `"drives": <n>`. The [metadata copies](/docs/operate/drives/#metadata-protection) on the drives go into the backup once, as `store/`, taken from the copy with the highest sequence, and the secrets come from `<data_directory>/secrets`, or from the first drive that holds them. Every drive must be available: the command refuses to back up a drive set with a drive missing, so heal it first. `chunk_bytes` then counts the shards, parity included.

Every file is a real copy, never a hard link, so the backup stays independent of the live data even on the same filesystem. Plan free space for the full size of the data directory. Files and directories are synced to disk before the command returns. If the command fails, it removes the partial destination, so you can retry with the same destination.

## Restore a backup

The server must be stopped, and the target `data_directory` must not hold existing Hangar data.

```sh
hangar backup restore /backups/2026-11-29 -c config.toml
```

| Flag | Default | Meaning |
|---|---|---|
| `-c`, `--config` | `config.toml` | Optional configuration file. The restore writes into its `data_directory`. |
| `<dir>` | required | Backup directory to restore. |

A backup of a drive set restores onto a configuration that lists the same number of drives in `[storage] drives`, none of them holding a `chunks` or `.hangar` directory; each drive gets its chunks and format back, so the restored node recognises its drive set. The metadata store is written to `<data_directory>/store` and the secrets to every drive; the first start copies the store onto the drives that hold the metadata copies and keeps it as `store.migrated-<date>`. A backup made before this release, with manifest version `1`, restores as before.

The command asks for confirmation; pass `--yes` when it runs without a terminal, as in a script. The restore checks the manifest, refuses to overwrite existing data, then copies the backup into the data directory. The copies are synced to disk and independent of the backup, so the server never writes into the backup afterwards. If the restore fails, it removes what it had copied. Start the server once it reports success.

## What a backup does not contain

A backup holds the metadata store, the stored objects and, when the server generated them, the secrets in `<data_directory>/secrets`, or `<drive>/.hangar/secrets` on a drive set (admin token and master key, kept with mode `0600`). Protect the backup like the data directory. Keep these next to it, in a separate safe place:

- **The configuration file**, if you use one. Restore needs `data_directory` from it or from `HANGAR_DATA_DIRECTORY`, and the server needs the rest.
- **The master key**, when it comes from `[security] master_key`, `HANGAR_MASTER_KEY` or `HANGAR_MASTER_KEY_FILE` rather than the generated file. The SSE-S3 keyring and the S3 secret keys are stored encrypted under it. Restored without the same master key, SSE-S3 objects cannot be decrypted and S3 keys stop working.
- **The audit log.** It lives at `<data_directory>/audit.log` by default and is not copied. See [Audit log](/docs/operate/audit/).

`backup create` and `backup restore` read `data_directory` the way the server does: the default `data`, the configuration file, then `HANGAR_DATA_DIRECTORY`. Neither writes a configuration file.

## Back up a Docker deployment

The image runs as user `10001` with `/data` as its working directory. Stop the container, run the backup from a one-off container that mounts the data volume and a backup directory owned by `10001`, then start the server again:

```sh
docker compose stop hangar
docker run --rm \
  -v /srv/hangar/data:/data \
  -v /srv/hangar/backups:/backups \
  ghcr.io/anclavehq/hangar:latest \
  backup create /backups/2026-11-29 -c /data/config.toml
docker compose start hangar
```

Use the same image tag as your server. Restore works the same way with `backup restore /backups/2026-11-29 -c /data/config.toml --yes`: the one-off container has no terminal, so the command needs `--yes`.

## Back up a whole cluster

A cluster backs up while it runs. Ask any node, through its admin API, to back up every node at the same instant:

```sh
hangar backup create /backups/2026-12-06 --cluster --server http://node-a:3000
```

| Flag | Default | Meaning |
|---|---|---|
| `--cluster` | off | Back up every node of the running cluster instead of a stopped data directory. |
| `--server` | from the CLI configuration | Admin API of any node of the cluster. |
| `<dir>` | required | Absolute path. Each node writes its part to `<dir>/<node id>` on its own filesystem, so the path must exist or be creatable on every node, by the user the server runs as. `<dir>/<node id>` must not exist yet. |

The command is `POST /admin/cluster/backup` with `{"dir": "/backups/2026-12-06"}`. It runs in four steps:

1. Every node pauses its chunk deletions: anti-entropy and the garbage collection sweep wait.
2. Every node takes a checkpoint of its metadata store and hard-links its chunks into a staging directory under its `data_directory`. This takes seconds and almost no space: a chunk deleted afterwards keeps its content in the staging directory.
3. Every node resumes its deletions.
4. Every node copies its staging directory to `<dir>/<node id>`, writes the manifest, then removes the staging directory.

Writes acknowledged before the command starts are in the backup. A write still running during step 2 can be in it or not. S3 traffic never stops. Each manifest names the backup and the node, here for node `a`:

```json
{
  "version": 2,
  "created_at": "2026-12-06T21:36:57Z",
  "store_bytes": 1253421,
  "chunk_bytes": 984271033,
  "chunk_files": 1248,
  "cluster": { "id": "5f0c9b2e7d1a4c3b8e6f2a9d0b7c4e1f", "node": "a" }
}
```

Every member of the layout must be up, or the command fails with `ClusterNodesDown`. One cluster backup runs at a time: a second one fails with `ClusterBackupRunning`. If a node fails before step 4, every node drops its staged copy and resumes deletions, and the command fails. If the copy of step 4 fails on a node, that node removes its part, the other parts stay complete, and the command names the node that failed: remove `<dir>` on every node before you try again into it. If the node that started the backup stops answering, the other nodes drop their staged copy and resume deletions after an hour. A node that stops during a backup removes its staging directory at its next start.

### Restore a whole cluster

Stop every node, then restore each node from its own part with its own configuration, into an empty data directory:

```sh
hangar backup restore /backups/2026-12-06/a -c /etc/hangar/a.toml
```

The restore refuses a part whose node differs from the `node_id` of the configuration. Start every node once all of them are restored. Nodes restored from the same cluster backup accept each other's copies: they resynchronise the [cluster-wide settings](/docs/cluster/overview/#cluster-wide-settings) and check their object metadata against each other, then serve, with no live peer and no `resync_wait`. The cluster then holds what the backup holds, and nothing written after it.

To restore a single node of a running cluster from a cluster backup, restore its part the same way. It is checked against its live peers like any [restored node](#restore-a-backup-of-a-cluster-node).

## Backups without downtime

A [cluster](#back-up-a-whole-cluster) backs up while it runs. A single server has no online backup: if it cannot stop, snapshot the volume that holds `data_directory` with your filesystem or volume manager (ZFS, btrfs, LVM). The snapshot must cover the whole data directory at one instant, and on a drive set every drive too, since the metadata copies live there. Hangar recovers from such a snapshot the way it recovers from a power cut. With `[storage] sync_writes = false`, the last writes before the snapshot may be missing.

## Routine

1. Stop the server and wait for it to exit.
2. Run `hangar backup create` into a new dated directory.
3. Start the server.
4. Now and then, restore the backup with a scratch configuration whose `data_directory` points to an empty directory, then run `hangar scrub run` with that configuration. See [Integrity scrub](/docs/operate/scrub/). A backup you never restored is not tested.

## Restore a backup of a cluster node

A backup taken with `backup create` on a stopped cluster node covers that node only. A restored node starts a new replication log and, at its first start, keeps its S3 and admin ports closed until a full resync of the [cluster-wide settings](/docs/cluster/overview/#cluster-wide-settings) from a peer succeeds; until then its peers cannot copy settings from it, so it cannot bring back an S3 key or IAM record deleted since the backup. Its object metadata is checked against the other nodes that own it before it answers reads with it, and an object none of them holds, deleted since the backup, is dropped. When you restore every node from separate node backups, no peer can answer that resync: set [`resync_wait`](/docs/cluster/setup/) on the restored nodes so they start after that delay, or take a [cluster backup](#back-up-a-whole-cluster), whose nodes vouch for each other.

## Limits

- A single server must be stopped for the whole backup. There is no incremental or point-in-time backup.
- A backup needs as much free space as the data it copies.
- Restore needs a data directory without existing Hangar data. It never merges into existing data.
- Take a backup before every upgrade. A newer release can write records an older release cannot read, so going back to an older release means restoring a backup taken before the upgrade.
- A cluster node rolled back to a disk or VM snapshot finds out from its peers at its next start, and is checked like a restored backup. See [cluster mode](/docs/cluster/overview/).

## Next

Check stored data for corruption: [Integrity scrub](/docs/operate/scrub/).
