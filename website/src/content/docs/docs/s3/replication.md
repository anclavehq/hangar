---
title: Bucket replication
description: Copy every version written to a bucket to a bucket on another Hangar server or any S3-compatible store.
---

This page shows you how to replicate a bucket to a remote bucket. At the end you will have a remote target, replication rules on the source bucket, versions arriving on the target with their status visible on the source, and a way to resend what the target is missing.

Replication is one-way and asynchronous: a write is acknowledged on the source first, then sent to the target in the background.

## Before you start

- Hangar seals the target secret key through the [KMS backend](/docs/operate/kms-keys/) with its default key, bound to the bucket and the target. With the built-in backend this needs a master key (generated on first start, or `[security] master_key` or `HANGAR_MASTER_KEY`, see [Configuration](/docs/configure/configuration/#secrets)); Vault and KES need none. When the KMS cannot be reached, declaring a target or setting rules answers `503`, and replication waits and retries until the KMS is back: no change is lost.
- Versioning must be enabled on the source bucket and on the target bucket. Hangar checks both when you set the rules.
- On the target, create an access key that can write to the target bucket. On a Hangar target, give it the `read`, `write`, `delete` and `replication` permissions; `replication` lets the target keep the source version ids (see [Version ids](#version-ids)).
- The key must also be allowed to run `HEAD` on the target bucket (`s3:ListBucket` on AWS S3 and MinIO): Hangar uses it to check that a target is up before it leaves a failing change to the heal pass (see [Delivery](#delivery)). Without it, a change a live target keeps failing is retried until another change goes through or the heal pass runs.

```sh
# on the target server
hangar bucket create photos-copy
hangar bucket versioning enable photos-copy
hangar access-key create -p read,write,delete,replication -b photos-copy
```

## Declare a remote target

A remote target belongs to a source bucket. Pass the secret key in `HANGAR_REMOTE_SECRET_KEY`, or type it when the CLI asks on a terminal, where it is not echoed, or pass it on the first line of standard input, so it stays out of your shell history:

```sh
export HANGAR_REMOTE_SECRET_KEY='...'
hangar replication target add photos \
  --endpoint https://s3.backup.example.com \
  --target-bucket photos-copy \
  --access-key HKEXAMPLE
```

Hangar checks that it can reach the target bucket with these credentials and that its versioning is enabled, then prints the target with its ARN, here with `-o json`:

```json
{
  "id": "3f9c2a7d1b4e8f60",
  "arn": "arn:hangar:replication::3f9c2a7d1b4e8f60:photos-copy",
  "endpoint": "https://s3.backup.example.com",
  "target_bucket": "photos-copy",
  "region": "us-east-1",
  "access_key_id": "HKEXAMPLE",
  "created_at": 1764412200000
}
```

- `--region` is the region used to sign requests, `us-east-1` by default.
- The endpoint is a scheme and a host, with an optional port: no path. Requests use path-style addressing.
- The secret key is never returned or logged. To change it, add a new target and point the rules at it.
- When the target refuses `HEAD` on its bucket, the target is still added and the answer carries a `warnings` list that says so; the CLI prints each warning on stderr and the server logs it too.
- `hangar replication target list photos` lists the targets. `hangar replication target delete photos <id>` removes one that no rule uses.

## Set the rules

Rules use the AWS replication configuration. `Destination` `Bucket` is the target ARN; `Role` is accepted and stored but not used:

```xml
<ReplicationConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Role></Role>
  <Rule>
    <ID>everything</ID>
    <Priority>1</Priority>
    <Status>Enabled</Status>
    <Filter><Prefix></Prefix></Filter>
    <DeleteMarkerReplication><Status>Enabled</Status></DeleteMarkerReplication>
    <ExistingObjectReplication><Status>Enabled</Status></ExistingObjectReplication>
    <Destination><Bucket>arn:hangar:replication::3f9c2a7d1b4e8f60:photos-copy</Bucket></Destination>
  </Rule>
</ReplicationConfiguration>
```

Send it with `PUT /photos?replication`, or with the AWS CLI:

```sh
aws --endpoint-url http://localhost:9000 s3api put-bucket-replication \
  --bucket photos \
  --replication-configuration file://replication.json
```

`GET /photos?replication` returns the rules and `DELETE /photos?replication` removes them and stops replication. Setting or deleting the rules needs an S3 key with the `admin` permission whose scope covers the bucket, as for bucket policies: a bucket policy cannot grant it, and any other key gets `403 AccessDenied`. Reading the rules needs `read`; the answer holds target ARNs, never credentials. The same rules can be set as JSON with `hangar replication rule set photos -f rules.json`, and read back with `hangar replication rule get photos`:

```json
{
  "rules": [
    {
      "id": "everything",
      "priority": 1,
      "enabled": true,
      "prefix": "",
      "delete_markers": true,
      "existing_objects": true,
      "target": "arn:hangar:replication::3f9c2a7d1b4e8f60:photos-copy"
    }
  ]
}
```

Rule elements:

| XML | JSON | Meaning |
|---|---|---|
| `ID` | `id` | Rule name, up to 255 characters, unique in the bucket |
| `Priority` | `priority` | When several rules to the same target match a version, the highest priority wins |
| `Status` | `enabled` | `Enabled` or `Disabled` |
| `Filter` `Prefix`, `Tag`, `And` | `prefix`, `tags` | Replicate only keys with this prefix and all these tags. A legacy `Prefix` directly under `Rule` is also accepted |
| `DeleteMarkerReplication` | `delete_markers` | Replicate delete markers. Not allowed on a rule that filters on tags |
| `DeleteReplication` | `version_deletes` | Replicate the permanent deletion of a version (`DELETE ?versionId=`). Off by default |
| `ExistingObjectReplication` | `existing_objects` | Send the versions already in the bucket when the rule is set |
| `SourceSelectionCriteria` `SseKmsEncryptedObjects` | `kms_encrypted` | Send SSE-KMS versions as SSE-KMS with the same key id instead of SSE-S3 |
| `Destination` `Bucket` | `target` | Target ARN from `hangar replication target add` |

A configuration holds 1 to 1000 rules, and each rule can send to a different target of the bucket. A rule whose target is not declared gets `400 InvalidArgument`; an unversioned source or target gets `400 InvalidRequest`.

While rules exist, suspending versioning on the source bucket is refused with `409 InvalidBucketState`.

## What is replicated

- Every new version: `PutObject`, browser POST uploads, `CopyObject` and completed multipart uploads.
- Delete markers, when the rule sets `DeleteMarkerReplication`.
- Permanent version deletions, when the rule sets `DeleteReplication`.
- With each version: `Content-Type`, `Content-Encoding`, `Content-Disposition`, `Cache-Control`, `Content-Language`, `Expires`, the website redirect, user metadata (`x-amz-meta-*`) and tags.
- Versions are sent in the order they were written for each key. Different keys are sent in parallel, up to `[replication] concurrency` requests per target (4 by default, see [Configuration](/docs/configure/configuration/#replication)).
- Objects above 64 MiB are sent as a multipart upload.

### Encryption

- SSE-S3 and SSE-KMS versions are decrypted on the source and sent over the connection to the target with `x-amz-server-side-encryption: AES256`, so the target encrypts them at rest with its own key. With `SseKmsEncryptedObjects` enabled, SSE-KMS versions are sent as `aws:kms` with the same key id, which the target must have.
- The target must therefore support SSE-S3: MinIO and RustFS need a KMS or an SSE master key configured. A target that refuses server-side encryption leaves those versions `FAILED`, with its answer in `last_error`, and the other versions keep replicating.
- SSE-C versions are not replicated: the source does not keep the customer key. They are marked `FAILED` and counted in `skipped_ssec`.
- Use an `https` endpoint when the data must stay encrypted in transit.

## Version ids

A Hangar target that receives the requests with a key holding the `replication` permission stores each version with the source version id and modification time, and marks it `REPLICA`. The two buckets then list the same versions under the same ids, and a version that arrives late never replaces a newer current version.

Other S3 stores (AWS S3, MinIO, RustFS) ignore those headers and give each version their own id and modification time.

## Replication status

`HEAD` and `GET` on the source return `x-amz-replication-status` for every version written while rules apply to it:

| Status | Meaning |
|---|---|
| `PENDING` | Written, not yet sent to every target |
| `COMPLETED` | Every target acknowledged it |
| `FAILED` | A target refused it or could not be reached. Hangar keeps retrying, and the heal pass and a resync send it again |
| `REPLICA` | On a Hangar target: this version was written by replication |

## Delivery

- Hangar records each change together with the write itself. An acknowledged write is never forgotten, even across a crash or restart; changes made while a target is unreachable wait on disk and are sent once it is back.
- A version is marked `COMPLETED` only after the target acknowledged it. Sends are checked against the source at send time: a version deleted in the meantime is skipped.
- Connection errors, `403`, `408`, `429` and `5xx` answers are retried with a backoff that doubles from 1 second up to 5 minutes. Other `4xx` answers, `501` and `505` will not change on retry: the version is marked `FAILED` and the next versions are sent.
- A change that a target keeps failing while it accepts other changes is left to the heal pass after 5 attempts, so one object does not hold up the others: the version stays `FAILED`, or the deletion pending. When no other change went through since the first failure, Hangar first checks with a `HEAD` on the target bucket that the target answers, then tries the change once more. While the target answers nothing, as during an outage, every change stays queued and is sent in order once it is back.
- A permanent version deletion that a rule replicates is recorded together with the deletion itself, and stays pending for the target until the target answers `2xx`, `404` or `400`. Failures are retried like versions: transient errors with the backoff above, other `4xx`, `501` and `505` answers by the heal pass.
- Each target keeps up to `[replication] queue_limit` changes waiting (1,000,000 by default). During a long outage, the oldest changes past the limit are dropped from the queue; the versions they describe stay `PENDING`, the version deletions stay pending, and the heal pass sends them.
- Replication pauses while the server is refusing uploads with `503 SlowDown`, and resumes when the load drops.
- A bucket without replication rules records nothing and costs nothing: no queue, no heal pass.

## Heal pass

Every `[replication] heal_interval` (15 minutes by default), Hangar scans each bucket that has enabled rules for version deletions a target has not acknowledged and for versions still `PENDING` or `FAILED` for it, and sends them again through the same checks as a normal send:

- A `PENDING` version or a pending deletion is sent once it is more than 5 minutes old, so the heal pass does not race the queue.
- A `FAILED` version or a rejected deletion waits between attempts: 5 minutes after the first failure, then twice as long after each new one, up to 24 hours. A change the target keeps rejecting is retried once a day, not on every pass. Only answers that will not change on retry, and heal-pass attempts while the target answers a `HEAD` on its bucket, count: the queue's own retries and an outage never push a change back, so once the target is reachable again the heal pass sends what the queue dropped within one `heal_interval`. A heal pass stops at the first change the target does not answer for.
- A deletion is sent only while the version is absent from the source and a rule still replicates its deletion. Otherwise it is dropped: the target never loses a version the source holds.
- A pass scans up to 100,000 versions and deletions and sends up to 1,000. Its position is saved, so the next pass, or the next start, continues where it stopped.
- The heal pass pauses while the server is refusing uploads with `503 SlowDown`, and sends one version at a time per target.
- SSE-C versions are never retried.

## Resync and existing objects

A resync walks every version of the source bucket and sends the ones the target is missing or holds with a different size or ETag:

```sh
hangar replication resync photos
hangar replication resync photos --target arn:hangar:replication::3f9c2a7d1b4e8f60:photos-copy
```

Run it after restoring or wiping a target, or to retry `FAILED` versions without waiting for the heal pass. Setting a rule with `ExistingObjectReplication` on a new target starts the same pass. Its progress is saved, so a restart continues where it stopped.

On a Hangar target, every version is checked by its id. On other stores, only the current version of each key can be compared, by key.

## Watch replication

`hangar replication status [bucket]` prints one row per target with its backlog, counters and last error. With `-o json` it prints the full entries as an array; `GET /admin/replication/status?bucket=photos` returns them under `targets`:

```json
{
  "targets": [
    {
      "bucket": "photos",
      "target": "arn:hangar:replication::3f9c2a7d1b4e8f60:photos-copy",
      "backlog": 12,
      "pending_deletes": 0,
      "oldest_pending_seconds": 3.4,
      "completed": 5120,
      "failed": 2,
      "skipped_ssec": 0,
      "bytes_sent": 734003200,
      "last_error": "raw.cr2@1764412200000000000-42: target answered 503",
      "last_error_at": "2026-11-29T10:31:02Z",
      "resync": { "running": false, "scanned": 5400, "sent": 280, "failed": 0, "started_at": "2026-11-29T09:00:00Z", "finished_at": "2026-11-29T09:04:10Z" },
      "heal": { "last_pass_at": "2026-11-29T10:45:00Z", "scanned": 5400, "resent": 3 }
    }
  ]
}
```

`backlog` counts the changes not processed yet. `pending_deletes` counts the version deletions the target has not acknowledged, including those waiting for the heal pass. `heal` gives the time and size of the last heal pass and the versions and deletions it resent since the server started. `completed`, `failed`, `skipped_ssec` and `bytes_sent` count since the server started. With [metrics](/docs/operate/metrics/#replication) on, `backlog`, `oldest_pending_seconds` and `pending_deletes` are published as gauges and the four totals as `hangar_replication_*_total` counters.

## Limits

- One-way only. Writes on the target are not sent back, and versions marked `REPLICA` are not replicated further.
- Versioning is required on both sides.
- SSE-C versions are not replicated.
- Tag changes made with `PutObjectTagging` after a write, Object Lock retention and legal holds, ACLs and checksums are not replicated.
- Permanent version deletions can only be matched on a Hangar target, which shares the source version ids.
- An object sent as a multipart upload gets a different ETag on the target.
- Changing a rule only starts an existing-object pass for a target the bucket did not replicate to before; run a resync to cover the others.
- Targets declared before secrets were sealed through the KMS stay readable with the master key. Hangar re-seals each one through the KMS the first time it opens it, so keep the master key until every target has replicated once. Changing the KMS default key does not affect existing targets: the key that sealed them must stay available.
- Deleting the bucket removes its targets, rules, pending deletions, resync and heal progress. Removing a target from the rules, or turning `DeleteReplication` off for it, drops its pending deletions.

Next: watch your server with [Metrics](/docs/operate/metrics/).
