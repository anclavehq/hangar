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

A write succeeds as soon as one copy is stored. If the second node is down or unreachable, the [anti-entropy](#background-work) pass restores the missing copy later.

### Erasure coding

With `ec_data_shards = k` and `ec_parity_shards = m`, each chunk is split into `k` data shards plus `m` parity shards, each stored on a different node. Any `k` shards rebuild the chunk, so the cluster tolerates the loss of `m` nodes.

| `k + m` | Storage overhead | Nodes it survives losing | Minimum nodes |
|---|---:|---:|---:|
| 2 + 2 | 2.00× | 2 | 4 |
| 4 + 2 | 1.50× | 2 | 6 |
| 4 + 3 | 1.75× | 3 | 7 |
| 6 + 3 | 1.50× | 3 | 9 |
| 8 + 4 | 1.50× | 4 | 12 |

The layout must list at least `k + m` nodes before any upload succeeds. A write succeeds once at least `k` shards are stored, and a read needs `k` shards.

With zones, shards spread over distinct zones first. Losing a whole zone is safe when no zone holds more than `m` shards of a chunk. That holds when you have at least `k + m` zones, or when the layout has exactly `k + m` nodes and no zone has more than `m` of them.

Set the same `k` and `m` on every node. You can turn erasure coding on for a cluster that already holds replicated data: those chunks stay readable, and each anti-entropy pass splits them into shards. Changing `k` or `m` once erasure-coded data exists is not supported. See [Limits](#limits).

### Object metadata

Each object's metadata lives on two nodes, a primary and a secondary, in both data modes. A write is acknowledged once the primary has it. The secondary receives it in the background. Reads try the primary first and fall back to the secondary. A node that was down replays the metadata writes it missed when it reconnects.

### Cluster-wide settings

Buckets, S3 keys, the SSE-S3 keyring, bucket configuration (encryption, Object Lock, lifecycle, CORS, tagging, website, logging), multipart uploads, object version records and the layout are copied to every node. A node that starts pulls a full copy of them from an active peer.

## Background work

- **Anti-entropy** runs on every node every hour. It copies back missing replicas, rebuilds missing erasure-coded shards from the surviving ones, and removes copies a node no longer owns once every owner holds them. A layout change starts a pass right away. You can also start one by hand.
- **Deep-scrub** checks erasure-coded data for silent corruption and repairs it. It runs only when you start it.
- **Scheduled scrub and lifecycle** run on one node only: the active node with the lowest node id. When it goes down, the next one takes over at its next tick.
- **Garbage collection** does not run in cluster mode. See [Limits](#limits).

## Security

All nodes share one 32-byte secret, `shared_secret_b64`. Nodes use it to authenticate each other on every connection and to sign the layout. A node with a different secret cannot join. You can [rotate the secret](/docs/cluster/operations/#rotate-the-shared-secret) without downtime.

The handshake rejects a peer whose clock differs by more than 30 seconds, so run NTP on every node.

Without TLS, cluster traffic is authenticated but not encrypted. Keep the cluster port on a private network, or turn on [mutual TLS](/docs/cluster/setup/#encrypt-cluster-traffic).

## Limits

- **Listing is per node.** `ListObjects` and `ListObjectsV2` return only the objects whose metadata the answering node holds. On a cluster of more than two nodes, a listing from one node misses objects stored elsewhere. `ListObjectVersions` asks every active node.
- **Writes are acknowledged before full replication.** A replicated write returns after one copy is stored, and metadata returns after the primary stores it. Losing that node before the background copy completes loses the write.
- **No garbage collection.** Data of deleted or overwritten objects stays on disk. Plan disk space accordingly.
- **Metadata catch-up is bounded.** A node that reconnects replays at most 1000 missed metadata writes per peer, and only those from the last 24 hours.
- **Cluster-wide settings are copied on a best-effort basis.** A node that misses an update while it runs gets it at its next restart. A deletion it misses is not replayed: a node that is down when you delete an S3 key, an IAM user, group, policy or role, or revoke a session, keeps accepting it after it comes back. Its restart can also bring back an older copy of a record changed while it was down, such as an access key before an `access-key update` that narrowed it. After such a change, once the node is back, repeat the deletion or the update through that node's admin API.
- **`k` and `m` are fixed once set.** Data written under other `k` and `m` values cannot be read after a change. Turning erasure coding on over replicated data is supported; turning it off again is not.
- **Draining does not move erasure-coded shards.** A draining node stops receiving replicated data and metadata, but still receives its erasure-coded shards.
- **Conditional writes are atomic per node.** `If-Match` and `If-None-Match` on uploads, copies and multipart completion are checked under a lock local to the node, so two nodes accepting a write for the same key at the same moment do not see each other.
- **Upgrade all nodes together.** Nodes only talk to peers that speak the same cluster protocol version, and releases can write records that older releases cannot read. Stop every node, upgrade, then start them.
- **Old escaped keys stay escaped.** Object keys written percent-escaped by old releases are not migrated in cluster mode. See [Object keys](/docs/reference/s3-compatibility/#object-keys).
- **One site.** Heartbeat timing assumes a local network. Zones protect against the loss of a rack or a room, not a remote data center.
- **Backups are per node.** `hangar backup create` covers the node it runs on. There is no coordinated snapshot of the whole cluster. See [Backup and restore](/docs/operate/backup-restore/).

## Next

Configure your first nodes: [Set up a cluster](/docs/cluster/setup/).
