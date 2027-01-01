---
title: Cluster mode
description: How several Hangar nodes share data, what protects it, and what cluster mode does not do yet.
sidebar:
  order: 1
  label: Overview
---

This page explains how a Hangar cluster stores and protects data, what you configure, and the limits to know before you run one. [Set up a cluster](/docs/cluster/setup/) walks through the configuration, and [Operate a cluster](/docs/cluster/operations/) covers day-to-day tasks.

Cluster mode is Beta.

## How a cluster works

A cluster is a set of Hangar servers running the same binary with a `[cluster]` section in their configuration. There is no external coordination service to run. Every node serves the S3 and admin APIs, so clients can talk to any node, usually through a load balancer. A node that does not hold the data a request needs fetches it from the peers that do.

Nodes talk to each other on a dedicated cluster port, set by `bind_addr` in `[cluster]`. Every node checks every other node with a heartbeat every `heartbeat` (500 ms by default). A node that misses three heartbeats is marked `down` and stops receiving new data until it answers again.

The **layout** is the list of nodes in the cluster: id, address, zone, capacity and tags of each one. It carries a version number and is signed with the cluster secret. Every node keeps a copy. Adding, draining or removing a node creates a new layout version, which spreads to all nodes, and they adjust without a restart.

## How data is protected

You choose one of two modes for object data when you create the cluster.

### Replication (default)

Each chunk of object data is written to two nodes. When the layout has two or more zones, the two copies always land in different zones. A node's `capacity` acts as a relative weight: a node with twice the capacity receives about twice the data.

A write succeeds once both copies are stored, written in parallel. When a node is marked down, its share of new chunks goes to the next node in line, so a cluster of three or more nodes keeps accepting uploads with one node down. A cluster of two nodes refuses uploads while one of them is down: the S3 API answers `503 ServiceUnavailable`, which S3 clients retry. A cluster of a single node keeps one copy.

An upload whose chunk is already stored reuses it, and first writes the copies that chunk is missing. If two copies cannot be stored, the upload fails with `503` instead of relying on a single copy.

### Erasure coding

With `ec_data_shards = k` and `ec_parity_shards = m`, each chunk is split into `k` data shards plus `m` parity shards, each stored on a different node. Any `k` shards rebuild the chunk, so the cluster tolerates the loss of `m` nodes.

| `k + m` | Storage overhead | Nodes it survives losing | Minimum nodes |
|---|---:|---:|---:|
| 2 + 2 | 2.00× | 2 | 4 |
| 4 + 2 | 1.50× | 2 | 6 |
| 4 + 3 | 1.75× | 3 | 7 |
| 6 + 3 | 1.50× | 3 | 9 |
| 8 + 4 | 1.50× | 4 | 12 |

The layout must list at least `k + m` nodes before any upload succeeds. A write succeeds once `k + 1` shards are stored (all `k + m` when `m` is 1), so one more failure cannot lose it, and a read needs `k` shards. Uploads therefore fail with `503 ServiceUnavailable` once more than `m - 1` of a chunk's nodes are down, while reads keep working with up to `m` nodes down. An upload that reuses a stored chunk first rewrites the shards it is missing.

With zones, shards spread over distinct zones first. Losing a whole zone is safe when no zone holds more than `m` shards of a chunk. That holds when you have at least `k + m` zones, or when the layout has exactly `k + m` nodes and no zone has more than `m` of them.

The cluster stores new chunks with the `k` and `m` recorded in its layout. To change them, or to turn erasure coding on or off, set the new values on every node and restart the nodes one at a time: the cluster switches once every node runs with them, and anti-entropy stores existing chunks again with the new values. Chunks stay readable meanwhile. See [Change erasure coding](/docs/cluster/operations/#change-erasure-coding).

### Object metadata

Each object's metadata survives as many node losses as its data: one with replication, `m` with erasure coding. With `f` that number, it lives on `2f + 1` nodes, or every node on a smaller cluster, and the same nodes keep it while one of them is down.

| Nodes | Data mode | Metadata copies | Write needs | Read needs |
|---|---|---:|---:|---:|
| 2 | replication | 2 | 2 | 1 |
| 3 or more | replication | 3 | 2 | 2 |
| 4 | erasure coding 2 + 2 | 4 | 3 | 2 |
| 6 or more | erasure coding 4 + 2 | 5 | 3 | 3 |

A write is acknowledged once `f + 1` copies have it, and a read asks enough copies to see every acknowledged write. Each copy remembers when and where it was written: the read returns the latest, and rewrites the copies that answered with an older one. A deletion leaves a tombstone, removed once every copy has it. A node that was down replays the metadata writes it missed when it reconnects, and an hourly sync sends every copy a node holds to the owners whose copy is missing or older. When too few copies answer, the request fails with `503 ServiceUnavailable`, which S3 clients retry, instead of answering with a version that may be out of date.

Writes to one object are serialised across the cluster, as on a single node. Before an upload, copy, multipart completion, deletion, or change of tags, retention or legal hold commits, the node takes a lease on the object key from a majority of its metadata owners, and from a majority of its former owners while metadata moves after a layout change. An owner accepts a write made under a lease only while it still grants that lease, so a node that paused past the 10-second lease cannot overwrite a later write. The next holder of the lease waits until the object version records the previous one wrote have reached it. `If-Match` and `If-None-Match` therefore hold across nodes, and two writers never lose each other's changes or versions. When no majority grants the lease within 10 seconds, the request fails with `503`.

Listings (`ListObjects`, `ListObjectsV2`, `ListObjectVersions`, lifecycle expiration, bucket deletion) merge the copies of every node and keep the latest of each object. They fail with `503` when more than `f` nodes do not answer.

When the layout changes, the metadata of an object can move to other nodes. Each node hands the copies it holds to their new owners right away, retries every 30 seconds until all of them are handed off, and reports it in its heartbeats. Until every node that is up has done so, reads ask every node and need all but `f` of them to answer, so objects stay readable and listed while they move. Data chunks move the same way through anti-entropy, and a chunk not yet on its new owners is read from the nodes that still hold it. Metadata written before 0.18 is stamped with its object's write time on the first sync after the upgrade.

### Cluster-wide settings

Buckets, S3 keys, IAM users, groups, policies, roles and sessions, the SSE-S3 keyring and the built-in KMS keys, bucket configuration (encryption, Object Lock, lifecycle, CORS, tagging, website, logging), multipart uploads, object version records and the layout are copied to every node.

Each node keeps an ordered log of the changes it accepts, deletions included, and every other node pulls it continuously. A node that was down replays, in order, every change it missed. Each record remembers when and where it last changed: when two nodes change the same record, the later change wins on every node. A deletion of a setting leaves a tombstone that is never removed, so an older copy of the record, from a node that missed the deletion or from a restored backup, cannot bring it back. Multipart upload records and object version records, written by the thousand, also leave tombstones, removed once they are older than `log_retention` and every node holds them.

A node too far behind a peer's log, which keeps at most the last million entries and none older than `log_retention`, resynchronises from a full copy of that peer: it keeps the newer version of each record and deletes the records the peer saw deleted. A node that restarts first pulls what it missed from the peers it can reach, then opens its S3 and admin ports. A node that has not caught up with every peer within `log_retention`, because it was stopped or a peer was down, does not open them until a full resync from a peer succeeds.

## Background work

- **Anti-entropy** runs on every node every hour. It copies back missing replicas, rebuilds missing erasure-coded shards from the surviving ones, and removes copies a node no longer owns once every owner holds them. A layout change starts a pass right away. You can also start one by hand.
- **Deep-scrub** checks erasure-coded data for silent corruption and repairs it. It runs only when you start it.
- **Scheduled scrub and lifecycle** run on one node only: the active node with the lowest node id. When it goes down, the next one takes over at its next tick.
- **Garbage collection** runs on the same node as scheduled scrub and lifecycle, every `[gc] interval`. It needs every node of the layout up and every metadata handoff finished; otherwise it skips the run and logs why. Each node then deletes the chunks and shards no object, object version or multipart upload part refers to anywhere in the cluster, except the ones written or reused while the run lasts and the ones younger than one hour.

## Security

All nodes share one 32-byte secret, `shared_secret_b64`. Nodes use it to authenticate each other on every connection and to sign the layout. A node with a different secret cannot join. You can [rotate the secret](/docs/cluster/operations/#rotate-the-shared-secret) without downtime. Every holder of the secret is trusted alike: a node names itself in replication requests, so a holder of the secret can act as any node.

On each new connection, both nodes prove that they hold the secret by answering a random challenge, and the node that connects checks that the expected node answers. A proof is valid for one connection between two nodes only. With TLS, it is also tied to the TLS session.

Without TLS, the handshake is authenticated, but the traffic after it is neither encrypted nor signed: a host that can intercept the network between two nodes can read and change it. Keep the cluster port on a private network, or turn on [mutual TLS](/docs/cluster/setup/#encrypt-cluster-traffic).

## Limits

- **Losing more nodes than the data mode tolerates stops reads.** On a cluster of three nodes with replication, a node left alone answers `503` to every object read until another one returns.
- **A node down holds back garbage collection.** A node that is down may hold the only record of an object its peers still store chunks for, so no node reclaims space until every node is back.
- **A node back from a long absence waits for a peer.** A node that has not caught up with every peer within `log_retention` keeps its S3 and admin ports closed at its next start until it resynchronises from a peer, and waits as long as no peer answers, logging an error every minute. This includes the last node of a two-node cluster whose peer is gone, and the first node started after an upgrade to 0.18. To start it without a peer, set `resync_wait` (or raise `log_retention` above its downtime): it then serves the deletions it missed until it reaches a peer.
- **A resync never deletes a record the peer does not hold.** A record the peer lacks may be one it has not received yet. Only a node restored from a backup drops the multipart upload and object version records the peer lacks. S3 keys, IAM records, bucket settings, multipart upload and object version records written before 0.18 have no change time and no tombstone: any later change or deletion overrides them, but a node that missed the deletion of one before the upgrade keeps it. List the S3 keys, IAM records and multipart uploads on a node that was down during a deletion before 0.18 and remove the ones that should be gone.
- **A node that stops without a clean shutdown starts a new log.** After a crash, a kill or a power loss, the node may have lost settings changes its peers already copied, even with `sync_writes = true` when the disk loses its cache. At its next start it starts a new replication log, tries a full resync from a reachable peer before serving, and its peers resynchronise from it in full.
- **A node rolled back to a disk or VM snapshot is checked like a restored backup.** Every node records, for each peer, the last settings entry it copied from it and the last object metadata change the peer reported. At start, a node asks its peers for these marks; when one is past what its disk holds, the disk went back in time, and the node treats its store as [restored from a backup](/docs/operate/backup-restore/). A peer that copies settings past the end of its log at run time triggers the same check. A rollback goes unnoticed only when no peer saw the node write after the snapshot: the writes it lost, at most those of its last heartbeat interval, are still held by the other owners, whose newer copies win.
- **A restored node resynchronises before it serves.** A node restored with `hangar backup restore` waits, like a node back from a long absence, until a full resync from a peer succeeds, and refuses to let peers copy settings from it until then, even once `resync_wait` lets it serve. Its object metadata is checked against the other owners first: it answers no read with it until every other owner has answered for each record, and drops the records none of them holds, which were deleted after the backup. Nodes restored from the same [cluster backup](/docs/operate/backup-restore/#back-up-a-whole-cluster) answer each other, so a whole cluster restored from one starts on its own. When every node is restored from separate node backups, none can answer: set `resync_wait`.
- **The shared secret is the trust boundary.** A peer that knows `shared_secret_b64` can join and write cluster-wide settings, which every node copies. With per-node certificates and [`tls_bind_node_id`](/docs/cluster/setup/#encrypt-cluster-traffic), a peer can only act under its own node id, but a node that is taken over can still change any setting. Keep the secret, the keys and the cluster port private.
- **A replicated record holds at most about 4 MiB.** A larger one is refused, because no peer could copy it. Bucket settings stay far below. In a versioned bucket, the record of an object takes 32 bytes per chunk, so an upload of more than about 129,000 chunks (500 GiB with the default 4 MiB chunks) fails: raise [`chunk_size`](/docs/configure/configuration/) to store larger objects.
- **Keep clocks in sync.** The later change to a record wins by clock, so a node whose clock lags its peers can see its change lose to an older one. Run NTP on every node.
- **Usage of a bucket created before 0.18 is estimated until it is counted.** Each write made under an object's lease adds its exact change to the writing node's share of the bucket usage, a cluster-wide setting every node reads, so quotas and `hangar bucket get` see the same exact usage everywhere, with nodes down too. A node stores its changes once a second: the other nodes see a write's change up to a second after it. A bucket created before 0.18 has no such count yet: its usage is estimated from the copies every node holds until the leader counts it from a listing, which it tries every minute and keeps only when no write landed in the bucket during the count. The leader recounts every bucket each hour, which corrects the change of a write that failed halfway or of a node that crashed before storing its last second of changes. As on a single node, the quota is checked before an upload starts, so uploads accepted at the same moment can pass it together.
- **Start 0.18 with the `k` and `m` the cluster already uses.** Releases before 0.18 do not record the values they wrote shards with. The first start of 0.18 records the values every node is configured with, so a change made during the upgrade leaves the existing shards unreadable. Change them once every node runs 0.18 and `hangar cluster status` shows the old values under `erasure_coding`.
- **Writes wait up to 10 seconds after a crash of most owners.** A node records at a clean shutdown when the last lease it granted ends, and grants again from that moment when it restarts, at once when no lease was live. After a crash it cannot know which leases it granted, so it grants none for 10 seconds, the length of a lease. When a majority of a key's owners crashed together, writes to that key wait that long.
- **Upgrading from 0.17 stops the cluster.** Releases before 0.18 speak only cluster protocol version 1 and cannot agree on another one, so every node stops for that upgrade. From 0.18 on, nodes upgrade one at a time. See [Upgrade](/docs/cluster/operations/#upgrade).
- **One site.** Heartbeat timing assumes a local network. Zones protect against the loss of a rack or a room, not a remote data center.
- **A cluster backup needs every node up.** `hangar backup create --cluster` pauses chunk deletions on every node while they stage, so a node that does not answer would leave its part out. See [Backup and restore](/docs/operate/backup-restore/#back-up-a-whole-cluster).

## Next

Configure your first nodes: [Set up a cluster](/docs/cluster/setup/).
