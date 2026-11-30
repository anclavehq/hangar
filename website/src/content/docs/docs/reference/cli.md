---
title: CLI
description: Every hangar subcommand and flag, from starting the server to managing buckets, keys and the cluster.
---

This page lists every `hangar` command and flag. Run `hangar <command> --help` for the same information in the terminal.

## How the CLI connects

Most commands are clients of the [admin API](/docs/reference/http-api/) of a running server:

- `--server`, `-s`: server URL. Default `http://localhost:8080`, or the `HANGAR_SERVER` environment variable.
- The admin token is read from `HANGAR_ADMIN_TOKEN`, then from the file named by `HANGAR_ADMIN_TOKEN_FILE`, then, for a loopback server URL only, from the generated `secrets/admin-token` under `HANGAR_DATA_DIRECTORY` (default `data`), and sent as a bearer token. On the server host, in the server's working directory, the CLI needs no setup.

```sh
export HANGAR_SERVER=http://localhost:8080
export HANGAR_ADMIN_TOKEN="<admin token>"
hangar bucket list
```

Five commands work locally instead and read the configuration the way the server does, from the optional file and the `HANGAR_*` environment: `server`, `healthcheck`, `config`, `backup` and `scrub`. They take `--config`, `-c` (default `config.toml`). Only `server` writes to the data directory on its own; `backup` and `scrub run` need the server to be stopped and never create a database.

Commands print their result as JSON.

Put flags before positional arguments: the CLI stops reading flags at the first argument, so `hangar bucket create --public assets` works and `hangar bucket create assets --public` ignores `--public`.

## server

Start the server.

```sh
hangar server --config /etc/hangar/config.toml
```

| Flag | Default | Description |
|------|---------|-------------|
| `--config`, `-c` | `config.toml` | Path to the optional configuration file |

With no file, the server starts with the defaults. On first start it generates the admin token and the master key into `<data_directory>/secrets/` when none is provided. See [Configuration](/docs/configure/configuration/).

## config

Write, validate and inspect the configuration. None of these commands starts the server or touches the data directory.

| Subcommand | Flags | Description |
|---|---|---|
| `config init` | `--path` (default `config.toml`) | Write a short commented file with the keys most people change. Refuses to overwrite an existing file. Mode `0600`. |
| `config check` | `--config`, `-c` | Validate the file and the environment. Prints warnings and errors, exits `0` when valid and `1` otherwise. |
| `config show` | `--config`, `-c` | Print the effective configuration as TOML, secrets redacted, with the source of each value (`default`, `file`, `env HANGAR_...`, secrets file) as a comment. Exits `1` when the configuration is invalid. |

```sh
hangar config init --path /etc/hangar/config.toml
hangar config check -c /etc/hangar/config.toml
hangar config show -c /etc/hangar/config.toml
```

## healthcheck

Send `GET /healthz` to the API listener from the configuration file and exit non-zero when the answer is not `200` within 2 seconds. A wildcard bind address is probed on loopback. With TLS on, the probe uses HTTPS and skips certificate verification. The Docker image uses this command as its health check.

| Flag | Default | Description |
|------|---------|-------------|
| `--config`, `-c` | `config.toml` | Path to the configuration file |

## status

Show the health report of `GET /status`. Without `HANGAR_ADMIN_TOKEN`, the report holds only the status and the server version.

| Flag | Default | Description |
|------|---------|-------------|
| `--server`, `-s` | `http://localhost:8080` | Server URL |

## bucket

Manage buckets and their configuration. Every `bucket` subcommand takes `--server`.

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket create` | `[--public]` `<bucket>` | Create a bucket, public if `--public` is set |
| `bucket list` | | List buckets |
| `bucket get` | `<bucket>` | Show bucket information |
| `bucket delete` | `[--force]` `<bucket>` | Delete a bucket. Without `--force` it must be empty. `--force` deletes its objects, versions and pending uploads too, and is refused on a bucket with Object Lock |
| `bucket public` | `[--off]` `<bucket>` | Make a bucket public, or private again with `--off` |
| `bucket quota` | `--max-bytes N` `--max-objects N` `<bucket>` | Set quotas. `0` means unlimited |
| `bucket versioning` | `--status enabled\|suspended` `<bucket>` | Enable or suspend versioning. `--status` is required |

### bucket encryption

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket encryption set` | `[--algorithm AES256\|aws:kms]` `[--kms-key-id ID]` `[--bucket-key-enabled]` `<bucket>` | Set default encryption. `--kms-key-id` names the KMS key for `aws:kms` (default `hangar-default`) |
| `bucket encryption get` | `<bucket>` | Show default encryption |
| `bucket encryption delete` | `<bucket>` | Remove default encryption |

See [Bucket encryption](/docs/s3/bucket-encryption/).

### bucket policy

| Command | Arguments | Description |
|---|---|---|
| `bucket policy set` | `--file <path>` `<bucket>` | Set the bucket policy from a JSON file |
| `bucket policy get` | `<bucket>` | Print the bucket policy |
| `bucket policy delete` | `<bucket>` | Remove the bucket policy |

### bucket public-access-block

| Command | Arguments | Description |
|---|---|---|
| `bucket public-access-block set` | `[--block-public-acls]` `[--ignore-public-acls]` `[--block-public-policy]` `[--restrict-public-buckets]` `<bucket>` | Set the public access block; omitted flags are `false` |
| `bucket public-access-block get` | `<bucket>` | Print the public access block |
| `bucket public-access-block delete` | `<bucket>` | Remove the public access block |

### bucket object-lock

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket object-lock enable` | `[--default-mode GOVERNANCE\|COMPLIANCE]` `[--default-days N]` `[--default-years N]` `<bucket>` | Turn on Object Lock, with an optional default retention. Versioning must be enabled first |
| `bucket object-lock get` | `<bucket>` | Show the Object Lock configuration |

The default retention is set only when `--default-mode` is given. See [Object Lock](/docs/s3/object-lock/).

### bucket website

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket website set` | `--index FILE` `[--error FILE]` `<bucket>` | Turn on static website hosting. `--index` is required |
| `bucket website get` | `<bucket>` | Show the website configuration |
| `bucket website delete` | `<bucket>` | Turn off website hosting |

See [Static website](/docs/s3/website/).

### bucket logging

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket logging set` | `--target-bucket NAME` `[--target-prefix PREFIX]` `<bucket>` | Write access logs to a target bucket. `--target-bucket` is required |
| `bucket logging get` | `<bucket>` | Show the logging configuration |
| `bucket logging delete` | `<bucket>` | Turn off access logging |

See [Bucket logging](/docs/s3/bucket-logging/).

### bucket tagging

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket tagging set` | `--tag key=value` (repeatable, alias `-t`) `<bucket>` | Replace all bucket tags. At least one `--tag` is required |
| `bucket tagging get` | `<bucket>` | Show bucket tags |
| `bucket tagging delete` | `<bucket>` | Remove all bucket tags |

See [Tagging](/docs/s3/tagging/).

### bucket cors

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket cors set` | `--file PATH` (alias `-f`) `<bucket>` | Set CORS rules from a JSON file `{"rules": [...]}` |
| `bucket cors get` | `<bucket>` | Show CORS rules |
| `bucket cors delete` | `<bucket>` | Remove CORS rules |

See [CORS](/docs/s3/cors/) for the rule fields.

### bucket lifecycle

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket lifecycle set` | `--file PATH` (alias `-f`) `<bucket>` | Set lifecycle rules from a JSON file `{"rules": [...]}` |
| `bucket lifecycle get` | `<bucket>` | Show lifecycle rules |
| `bucket lifecycle delete` | `<bucket>` | Remove lifecycle rules |
| `bucket lifecycle run` | | Start a lifecycle pass on all buckets in the background and print its status |
| `bucket lifecycle run status` | | Show the state, times, counts and last error of the last manual pass |

See [Lifecycle](/docs/s3/lifecycle/) for the rule fields.

### bucket remote

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket remote add` | `--endpoint URL` `--target-bucket NAME` `--access-key ID` `[--region R]` `<bucket>` | Declare a replication target and print its ARN. The secret key is read from `HANGAR_REMOTE_SECRET_KEY`, or from standard input when it is unset |
| `bucket remote list` | `<bucket>` | List the targets of a bucket, without secrets |
| `bucket remote remove` | `<bucket> <target-id>` | Remove a target no rule uses |

### bucket replication

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `bucket replication set` | `--file PATH` (alias `-f`) `<bucket>` | Set replication rules from a JSON file `{"rules": [...]}` |
| `bucket replication get` | `<bucket>` | Show replication rules |
| `bucket replication delete` | `<bucket>` | Remove replication rules and stop replicating |
| `bucket replication resync` | `[--target ARN]` `<bucket>` | Send again every version missing or different on the targets |
| `bucket replication status` | `[bucket]` | Show progress per target |

See [Bucket replication](/docs/s3/replication/) for the rule fields.

## s3keys

Manage S3 access keys. Every subcommand takes `--server`.

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `s3keys create` | `--perm P` (repeatable, alias `-p`, required) `[--bucket NAME]` (repeatable, alias `-b`) | Create a key. The secret is printed once |
| `s3keys update` | `--perm P` (required) `[--bucket NAME]` `<access-key-id>` | Replace the permissions and bucket list of a key |
| `s3keys list` | | List keys, without secrets |
| `s3keys delete` | `<access-key-id>` | Delete a key |

Permissions are `read`, `write`, `delete`, `admin` and `replication`. `replication` lets a key write versions with the version id and time of a source bucket; give it to the key a [replication](/docs/s3/replication/) source uses on this server. Without `--bucket`, the key can access every bucket.

```sh
hangar s3keys create -p read -p write -b photos
```

## sse

Manage the key behind SSE-S3. Every subcommand takes `--server`. See [Key rotation](/docs/operate/key-rotation/).

| Command | Arguments | Description |
|---------|-----------|-------------|
| `sse list` | | Show the KMS default key and the legacy keyring entries |
| `sse rotate` | | Add a version to the KMS default key |

## kms

Manage KMS keys. Every subcommand takes `--server`. See [KMS backends and keys](/docs/operate/kms-keys/).

| Command | Arguments | Description |
|---------|-----------|-------------|
| `kms create` | `[--description TEXT]` `[key-id]` | Create a key. Without an id, a UUID is generated |
| `kms list` | | List keys and whether each is enabled |
| `kms show` | `<key-id>` | Show a key with its latest version |
| `kms rotate` | `<key-id>` | Add a version to a key: new objects use it, existing objects stay readable |
| `kms rewrap` | `[--bucket NAME]` | Start or resume the job that re-seals stored data keys under the latest key version |
| `kms rewrap status` | | Show the rewrap job progress |
| `kms enable` | `<key-id>` | Enable a key |
| `kms disable` | `<key-id>` | Disable a key: objects encrypted with it can no longer be read or written |

## audit

| Command | Flags | Description |
|---------|-------|-------------|
| `audit tail` | `--limit N`, `-n N` (default `100`, maximum `1000`), `--server` | Show the most recent audit events |

See [Audit](/docs/operate/audit/).

## backup

Offline backup and restore. Stop the server first. See [Backup and restore](/docs/operate/backup-restore/).

| Command | Flags | Description |
|---------|-------|-------------|
| `backup create` | `--output DIR`, `-o DIR` (required, must not exist), `--config` | Write a consistent backup of the data directory |
| `backup restore` | `--input DIR`, `-i DIR` (required), `--config` | Restore a backup into the configured data directory, which must be empty |

## scrub

| Command | Flags | Description |
|---------|-------|-------------|
| `scrub run` | `--config`, `--dry-run`, `--rate N` | Verify stored data, quarantine corrupt data and report missing references. Stop the server first |

`--dry-run` reports findings without quarantining anything. `--rate` limits the scan in bytes per second; `0` (default) means unlimited. See [Scrub](/docs/operate/scrub/).

## cluster

Inspect and manage a cluster. See [Cluster mode](/docs/cluster/overview/). Every subcommand except `init` takes `--server` and answers with an error on a single-node server.

| Command | Arguments and flags | Description |
|---------|---------------------|-------------|
| `cluster status` | | Show this node's view of the cluster |
| `cluster init` | see below | Generate a shared secret and print a `[cluster]` configuration block |
| `cluster node remove` | `<node-id>` | Remove a node from the layout. A node cannot remove itself |
| `cluster node drain` | `<node-id>` | Mark a node as draining: it keeps serving reads and data moves off it. With erasure coding it still receives shards; see [Cluster operations](/docs/cluster/operations/) |
| `cluster layout show` | | Show the applied layout |
| `cluster layout apply` | `<path>` | Apply a layout from a JSON file. Its version must be greater than the current one |
| `cluster anti-entropy run` | | Run an anti-entropy repair pass |
| `cluster deep-scrub run` | | Run a deep-scrub pass. Requires erasure coding |
| `cluster secret status` | | Show the fingerprints of the current and previous shared secrets |

`cluster init` flags:

| Flag | Default | Description |
|------|---------|-------------|
| `--bind-addr` | `:7000` | Cluster RPC address, written as `bind_addr`. `--listen` is an alias |
| `--seed` | | Seed `host:port`, repeatable. Omit on the first node |
| `--node-id` | hostname | Node ID |
| `--zone` | | Zone label |
| `--capacity` | | Capacity weight |
| `--out`, `-o` | stdout | Write the block to a file, created with mode `0600` |

Next: [Admin API](/docs/reference/http-api/).
