---
title: Operate a cluster
description: Check cluster health, add, drain and remove nodes, repair data and rotate the shared secret.
sidebar:
  order: 3
---

This page covers the day-to-day tasks on a running cluster: checking health, changing membership, triggering repairs, rotating the secret, and upgrading.

The `hangar cluster` commands call the admin API of one node. They read the admin token from `HANGAR_ADMIN_TOKEN`, `HANGAR_ADMIN_TOKEN_FILE` or, for a loopback `--server`, the node's generated `data/secrets/admin-token`, and the node from `--server` (`-s`), or `HANGAR_SERVER`, default `http://127.0.0.1:8080`. On a node without cluster mode, the cluster endpoints answer `503`. The admin API listens on `127.0.0.1:8080` by default; to send commands to another node, as in the examples with `--server http://10.0.0.1:8080`, bind its `[api] bind_addr` to a private address. They print a table by default; the examples below add `-o json` to show the fields. These commands are recorded in the [audit log](/docs/operate/audit/).

## Check cluster health

```sh
hangar cluster status -o json
```

```json
{
  "self": "n1",
  "view_version": 14,
  "layout_version": 3,
  "heartbeat_ms": 500,
  "eager_rebalances": 2,
  "nodes": [
    {
      "id": "n2",
      "addr": "10.0.0.2:7000",
      "zone": "rack-b",
      "generation": 0,
      "last_seen_ms": 1764412980123,
      "status": "active"
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `self` | Id of the node that answered. |
| `view_version` | Version of this node's membership view. It rises on every change it observes. |
| `layout_version` | Layout this node applies. All nodes should report the same value. |
| `eager_rebalances` | Anti-entropy passes started by layout changes since this node started. |
| `nodes[].status` | `active` when heartbeats arrive, `down` after three missed heartbeats, `unknown` for a node listed in the layout but never reached. |

The same view is available as [metrics](/docs/operate/metrics/#cluster) on every node.

## Inspect and edit the layout

```sh
hangar cluster layout get -o json > layout.json
```

The layout holds a `version` and one entry per node with `id`, `addr`, `zone`, `capacity`, `tags`, and `status` for a draining node. Use it to change the zone, capacity or tags of a node that has already joined: edit the file, raise `version` above the current one, and apply it:

```sh
curl -X PUT -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  --data @layout.json \
  http://localhost:8080/admin/cluster/layout
```

The node signs the new layout and passes it to the others. A layout whose `version` is not above the current one is refused with `400`. `hangar cluster layout apply -f layout.json` does the same from the CLI.

## Add a node

Start the new node with the shared secret and `seeds` pointing to any existing node, as in [Join more nodes](/docs/cluster/setup/#join-more-nodes). The layout gains a version, every node picks it up, and each starts an anti-entropy pass to move data toward the new member.

## Drain a node

```sh
hangar cluster node drain n3
```

A draining node stays in the layout and keeps serving reads, but receives no new replicated data and no new object metadata. Under erasure coding it still receives its shards, so draining does not empty it. In the layout, a draining node shows `"status": 4`.

## Remove a node

```sh
hangar cluster node remove n3 --server http://10.0.0.1:8080
```

Send the request to another node: a node refuses to remove itself. The layout gains a version without `n3`, and the remaining nodes start an anti-entropy pass. Stop the `n3` process afterwards.

To take a node out cleanly, drain it, wait for traffic to settle, remove it, run an anti-entropy pass on the remaining nodes, then stop it.

## Repair data

Anti-entropy runs every hour on every node and after every layout change. Start a pass by hand after a node comes back or after a removal:

```sh
hangar cluster anti-entropy run -o json
```

```json
{ "scanned": 1520, "pulled": 12, "reconstructed": 0, "deleted": 3, "errors": 0, "duration_ms": 8421 }
```

| Field | Meaning |
|---|---|
| `scanned` | Chunks this node checked: those its object metadata references and those on its disk. |
| `pulled` | Missing copies or shards fetched from peers. |
| `reconstructed` | Erasure-coded shards rebuilt from surviving shards. |
| `deleted` | Local copies removed because another node owns them and holds them. |
| `errors` | Chunks that could not be repaired in this pass. |

A pass covers the node that runs it. Run it on each node for a cluster-wide repair. A pass does nothing while the node sees no active peer.

## Check erasure-coded data

```sh
hangar cluster deep-scrub run -o json
```

Deep-scrub reads every shard of each chunk the node references or stores, checks that they decode to the original data, finds a corrupt shard, and rewrites it. It needs erasure coding; without it the endpoint answers `400`. It reads `k + m` shards per chunk, so run it off-peak, on each node.

```json
{ "scanned": 1520, "verified": 1519, "corrupt": 1, "repaired": 1, "skipped": 0, "errors": 0, "duration_ms": 61234 }
```

For replicated data, use the [integrity scrub](/docs/operate/scrub/).

## Rotate the shared secret

`shared_secret_b64` accepts up to two comma-separated entries. A node signs with the first and accepts both. Rotate in three rolling passes, restarting one node at a time and waiting for it to show `active` before the next:

1. Set `shared_secret_b64 = "<old>,<new>"` on every node. Nodes still sign with the old secret and start accepting the new one.
2. Set `shared_secret_b64 = "<new>,<old>"` on every node. Nodes now sign with the new secret and still accept the old one.
3. Set `shared_secret_b64 = "<new>"` on every node. Each node re-signed its stored layout with the new secret when it restarted in the previous pass, so it starts without the old one.

Do not change the layout while a rotation is in progress: a layout received from a node that still signs with the old secret is stored as is, and the node holding it cannot start once the old secret is removed.

Between passes, check that every node reports the expected fingerprints:

```sh
hangar cluster secret status -o json
```

```json
{ "primary_fingerprint": "ab12cd34ef567890", "has_previous": true, "previous_fingerprint": "9988aabbccddeef0" }
```

The fingerprints identify each secret without revealing it.

## When a node fails

| Event | What happens |
|---|---|
| A node stops answering | After three missed heartbeats (1.5 s by default) it is `down`. New replicated data and metadata go to other nodes. Reads use the other copy, or rebuild from `k` shards under erasure coding. |
| A replicated write while a node is down | Before the node is marked `down`, a write that needs it fails with `503 ServiceUnavailable` and the client retries. Once it is `down`, its share goes to the next node. On a two-node cluster, writes keep failing until the node returns. |
| An erasure-coded write while nodes are down | It succeeds if `k + 1` shards are stored (all of them when `m` is 1), otherwise it fails with `503 ServiceUnavailable`. The node that owns a missing shard rebuilds it in its next anti-entropy pass. |
| The node comes back | It replays the metadata writes it missed, within the [limits](/docs/cluster/overview/#limits). Missing copies return with the next anti-entropy pass; start one by hand to speed it up. |
| The node running scheduled jobs goes down | The active node with the next lowest id takes over the scheduled scrub and lifecycle. |

## Upgrade

1. Take a [backup](/docs/operate/backup-restore/) of each node. Each node must be stopped for its backup.
2. Stop every node.
3. Install the new release on every node.
4. Start the nodes and check `hangar cluster status` on each.

Nodes refuse peers that speak another cluster protocol version, so a mixed cluster does not form.

## Limits

- Cluster operations are not recorded in the [audit log](/docs/operate/audit/).

## Next

See every command and flag: [CLI reference](/docs/reference/cli/).
