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
  "erasure_coding": "4+2",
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
| `erasure_coding` | How the cluster stores new chunks: `k+m`, or `replication`. |
| `protocol` | Cluster protocol version every node of the layout speaks. |
| `nodes[].protocol` | Highest cluster protocol version that node speaks. |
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

The node signs the new layout and passes it to the others. A layout whose `version` is not above the current one is refused with `400`. When two nodes apply different layouts at the same version, every node switches to the one applied last and logs a warning. Check the result with `hangar cluster layout get`. `hangar cluster layout apply -f layout.json` does the same from the CLI.

## Add a node

Start the new node with the shared secret and `seeds` pointing to any existing node, as in [Join more nodes](/docs/cluster/setup/#join-more-nodes). The layout gains a version, every node picks it up, and each starts an anti-entropy pass to move data toward the new member.

## Drain a node

```sh
hangar cluster node drain n3
```

A draining node stays in the layout and keeps serving reads, but receives no new chunk, shard or object metadata. Its next anti-entropy pass hands each chunk and shard it holds to the node that now owns it, and deletes its copy once that node has it. Under erasure coding, removing a node from the shard placement moves some other shards between the remaining nodes too. The node is empty when a pass on it reports `"scanned": 0`. In the layout, a draining node shows `"status": 4`.

## Remove a node

```sh
hangar cluster node remove n3 --server http://10.0.0.1:8080
```

Send the request to another node: a node refuses to remove itself. The layout gains a version without `n3`, and the remaining nodes start an anti-entropy pass. Stop the `n3` process afterwards.

To take a node out cleanly, drain it, run anti-entropy passes on it until one reports `"scanned": 0`, remove it, then stop it.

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

Deep-scrub checks the shards of the current `k` and `m`. Shards left from earlier values are checked when anti-entropy stores their chunk again.

## Change erasure coding

You can change `k` and `m`, turn erasure coding on over replicated data, or turn it off, without stopping the cluster:

1. Check that the layout lists at least `k + m` nodes that are not draining.
2. On each node in turn, set the new `ec_data_shards` and `ec_parity_shards`, restart it, and wait until `hangar cluster status` shows it `active`.
3. Once the last node runs with the new values and every node is up, the leader switches the cluster to them and `erasure_coding` shows the new values. Until then the cluster keeps storing with the previous ones, whatever each node is configured with.
4. The switch is a layout change, so anti-entropy starts on every node: it stores each chunk again with the new values, then deletes the earlier copies or shards. Run `hangar cluster anti-entropy run` on each node to finish sooner.

Chunks stay readable throughout. Until anti-entropy has stored a chunk again, it takes the space of both forms, so check free space first. Changing `m` also changes how many nodes keep each object's metadata: it moves to its new owners like after any layout change. A node configured with values the cluster does not use logs it at start, and the leader logs why it cannot switch, for example when the layout has fewer than `k + m` nodes.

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
| The node comes back | It replays the changes to [cluster-wide settings](/docs/cluster/overview/#cluster-wide-settings) it missed, deletions included, before it serves again, and the metadata writes it missed, within the [limits](/docs/cluster/overview/#limits). Missing copies return with the next anti-entropy pass; start one by hand to speed it up. |
| The node running scheduled jobs goes down | The active node with the next lowest id takes over the scheduled scrub and lifecycle. |

## Upgrade

From 0.18 on, a release also speaks the cluster protocol of the release before it, and two nodes use the highest version both speak. Upgrade one node at a time:

1. Stop the node and take a [backup](/docs/operate/backup-restore/) of it.
2. Install the new release and start the node.
3. Wait until `hangar cluster status` shows it `active`, then move to the next node.

`protocol` in `hangar cluster status` is the version every node speaks, and `nodes[].protocol` the version each one runs. It reaches the new version once the last node is upgraded; a change older releases cannot handle waits until then. A node refuses a peer whose versions do not overlap its own, so upgrade through every release that raised the protocol version.

0.19 brought protocol version 3, which replaces the handshake between nodes. Until every node speaks it, upgraded nodes still accept the older handshake, so finish the upgrade without leaving the cluster on two releases. Once every node has reported version 3, each node logs it, refuses the older handshake and remembers that choice across restarts:

- Add new nodes after the upgrade, on the same release.
- To return to a release that speaks only version 2, stop every node, install it on every node, then start them. Stop every node again for the next upgrade.

From 0.17 or earlier, which speak only version 1, stop every node, install 0.18 on every node, then start them.

## Limits

- Cluster operations are not recorded in the [audit log](/docs/operate/audit/).

## Next

See every command and flag: [CLI reference](/docs/reference/cli/).
