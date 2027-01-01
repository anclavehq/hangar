---
title: Set up a cluster
description: Configure the first node, join more nodes, and choose replication or erasure coding.
sidebar:
  order: 2
---

This page takes you from single servers to a running cluster: generate the shared secret, start the first node, join the others, and check that they see each other.

## Before you start

- **Same release everywhere.** Every node runs the same Hangar version.
- **Reachable cluster addresses.** Each node advertises its `bind_addr` address to the others, so set it to an address peers can reach, such as `10.0.0.1:7000`, not `:7000` or `0.0.0.0:7000`. Open that port between nodes only.
- **Synced clocks.** When two nodes change the same record, the later clock wins. Run NTP.
- **Same master key.** Set the same `[security] master_key`, `HANGAR_MASTER_KEY` or `HANGAR_MASTER_KEY_FILE` on every node. The built-in KMS keys, the SSE-S3 keyring and S3 keys are copied between nodes encrypted under it. A node in cluster mode never generates its own master key.
- **Admin token.** Each node generates its own admin token on first start unless you set `[api] admin_token`, `HANGAR_ADMIN_TOKEN` or `HANGAR_ADMIN_TOKEN_FILE`. Set the same one everywhere to drive every node with one token. See [Configuration](/docs/configure/configuration/).
- **Data protection mode.** Choose replication or erasure coding. You can move from replication to erasure coding later, but `k` and `m` cannot change once erasure-coded data exists. See [How data is protected](/docs/cluster/overview/#how-data-is-protected).

## Generate the cluster block

`hangar cluster init` generates a random 32-byte secret and prints a `[cluster]` block to paste into the configuration:

```sh
hangar cluster init --bind-addr 10.0.0.1:7000 --node-id n1 --zone rack-a
```

```toml
[cluster]
enabled = true
bind_addr = "10.0.0.1:7000"
shared_secret_b64 = "q3Jb...base64...="
node_id = "n1"
zone = "rack-a"
```

| Flag | Default | Meaning |
|---|---|---|
| `--bind-addr` | `:7000` | Cluster address of this node. |
| `--seed` | none | Address of an existing node, repeatable. Omit on the first node. |
| `--node-id` | hostname | Node id. Left out of the block when unset. |
| `--zone` | none | Zone label. |
| `--capacity` | none | Relative weight for data placement. |
| `--out` | stdout | Write the block to this file, with mode `0600`. |

Run it once. Copy the same `shared_secret_b64` to every node and change only `bind_addr`, `node_id`, `zone`, `capacity` and `seeds` per node.

## Start the first node

Merge the block into the first node's `config.toml`, with no `seeds`:

```toml
[cluster]
enabled           = true
node_id           = "n1"
bind_addr         = "10.0.0.1:7000"
shared_secret_b64 = "<base64 secret>"
zone              = "rack-a"
```

On its first start, the node creates layout version 1 with itself as the only member.

## Join more nodes

Give each new node the same secret and at least one existing node in `seeds`:

```toml
[cluster]
enabled           = true
node_id           = "n2"
bind_addr         = "10.0.0.2:7000"
shared_secret_b64 = "<base64 secret>"
seeds             = ["10.0.0.1:7000"]
zone              = "rack-b"
```

On its first start, the node contacts the seeds, gets added to the layout, and receives the cluster-wide settings. If no seed answers, it retries for about two minutes, then the server exits with an error. List several seeds so a join works while one of them is down.

Seeds are used only for that first join. Once a node holds a layout, it reconnects to the nodes in it and ignores `seeds`. To change the zone, capacity or tags of a node that already joined, [edit the layout](/docs/cluster/operations/#inspect-and-edit-the-layout).

## Check the cluster

```sh
hangar cluster status
```

Every node should appear with status `active`, and `layout_version` should be the same on all of them. See [Check cluster health](/docs/cluster/operations/#check-cluster-health).

## Turn on erasure coding

Add the same values to every node:

```toml
[cluster]
ec_data_shards   = 4
ec_parity_shards = 2
```

Uploads fail until the layout lists at least `k + m` nodes, here 6. Start all nodes, check that they are `active`, then let clients in. Both values must be `0` (replication) or both positive, with `k + m` at most 256.

## Encrypt cluster traffic

Cluster TLS is mutual: every node presents a certificate and checks its peers against a shared CA.

```toml
[cluster]
tls_cert        = "/etc/hangar/node.crt"
tls_key         = "/etc/hangar/node.key"
tls_ca          = "/etc/hangar/ca.crt"
tls_server_name = "hangar-cluster"
```

`tls_cert`, `tls_key` and `tls_ca` are all required once one of them is set; the server refuses to start otherwise. Each certificate must be valid for both server and client use, and must match `tls_server_name` when you set it, or the host part of each node's `bind_addr` address when you do not (an IP address needs an IP entry in the certificate). A node with TLS and a node without cannot talk, so switch all nodes at once.

Every node also refuses a heartbeat, a replication pull or a join that names another node than the one the connection authenticated as. With the shared secret alone, a node can still authenticate under any id. To tie each id to a certificate, give every node its own certificate whose common name or a DNS name is its `node_id`, and set `tls_bind_node_id = true` on every node: a peer whose certificate does not name the id it claims is refused at the handshake, whichever side opened the connection.

## Cluster keys

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | Turn cluster mode on. |
| `node_id` | hostname | Unique id of this node. |
| `bind_addr` | required | Cluster address, also advertised to peers. Replaces `listen`, which still loads with a warning. |
| `shared_secret_b64` | required | Base64 of a 32-byte secret, the same on every node. Accepts two comma-separated entries during a [rotation](/docs/cluster/operations/#rotate-the-shared-secret). |
| `seeds` | none | Existing nodes to contact on the first start. |
| `zone` | none | Zone label. Copies and shards spread across zones first. |
| `capacity` | none | Relative weight for data placement. Nodes without it count as equal. |
| `tags` | none | Labels shown in the layout. They do not affect placement. |
| `heartbeat` | `"500ms"` | Heartbeat interval, at least `10ms`. A node is `down` after three missed heartbeats. |
| `log_retention` | `"168h"` | How long the replication log of [cluster-wide settings](/docs/cluster/overview/#cluster-wide-settings) is kept, at least `1s`. A node stopped longer resynchronises from a peer before serving. Set the same value on every node. |
| `resync_wait` | `"0s"` | How long a node that must resynchronise before serving waits for a peer. `0s` waits forever. Once a set value has passed, the node serves its possibly stale settings and logs an error. At least `1s` when set. |
| `ec_data_shards` | `0` | Erasure coding `k`. `0` with `ec_parity_shards = 0` means replication. |
| `ec_parity_shards` | `0` | Erasure coding `m`. |
| `tls_cert` | none | Node certificate for cluster TLS. |
| `tls_key` | none | Private key of that certificate. |
| `tls_ca` | none | CA that signs every node certificate. |
| `tls_server_name` | none | Name checked in peer certificates. |
| `tls_bind_node_id` | `false` | Require each peer's certificate to carry its `node_id` as common name or DNS name. Needs TLS. |

## Next

Run day-to-day tasks: [Operate a cluster](/docs/cluster/operations/).
