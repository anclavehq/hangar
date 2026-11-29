---
title: Event notifications
description: Send an HTTP webhook for every object created or removed in a bucket, in the AWS S3 event format.
---

This page shows you how to have Hangar call a webhook each time an object is created, deleted or expired in a bucket. At the end you will have a webhook target in `config.toml`, a notification configuration on a bucket, and a way to watch delivery.

## Declare a webhook target

Targets live in the server configuration. Each one has an `id` that buckets refer to:

```toml
[[notify.webhook]]
id         = "audit"
endpoint   = "https://hooks.example.com/hangar"
auth_token = "change-me"
```

Restart the server after editing the file. See [Configuration](/docs/configure/configuration/#notify) for every key and its default.

## Configure a bucket

AWS S3 has no webhook destination, so Hangar uses a queue ARN that names the target:

```
arn:hangar:sqs::<target-id>:webhook
```

Send `PUT /photos?notification` with a `QueueConfiguration` per rule:

```xml
<NotificationConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <QueueConfiguration>
    <Id>new-images</Id>
    <Queue>arn:hangar:sqs::audit:webhook</Queue>
    <Event>s3:ObjectCreated:*</Event>
    <Filter>
      <S3Key>
        <FilterRule><Name>prefix</Name><Value>uploads/</Value></FilterRule>
        <FilterRule><Name>suffix</Name><Value>.jpg</Value></FilterRule>
      </S3Key>
    </Filter>
  </QueueConfiguration>
</NotificationConfiguration>
```

With the AWS CLI:

```sh
aws --endpoint-url http://localhost:9000 s3api put-bucket-notification-configuration \
  --bucket photos \
  --notification-configuration '{"QueueConfigurations":[{"Id":"new-images","QueueArn":"arn:hangar:sqs::audit:webhook","Events":["s3:ObjectCreated:*"]}]}'
```

`GET /photos?notification` returns the stored configuration. A `PUT` with an empty `<NotificationConfiguration/>` removes every rule. Deleting the bucket removes its configuration.

Rules:

- `Id` is optional; Hangar generates one when it is missing. Ids must be unique within the bucket.
- `Event` is required, at least once per rule. A rule may combine `prefix` and `suffix` filters, one of each.
- A `Queue` that is not a Hangar webhook ARN, or names a target that is not in `config.toml`, gets `400 InvalidArgument` "A specified destination ARN does not exist or is not well-formed".
- `TopicConfiguration`, `CloudFunctionConfiguration` and `EventBridgeConfiguration` get `400 InvalidArgument`.

## Event types

| Event | Sent when |
|---|---|
| `s3:ObjectCreated:Put` | `PutObject` or a native API upload |
| `s3:ObjectCreated:Post` | A [browser POST upload](/docs/s3/post-policy/) |
| `s3:ObjectCreated:Copy` | `CopyObject` |
| `s3:ObjectCreated:CompleteMultipartUpload` | A multipart upload completes |
| `s3:ObjectRemoved:Delete` | An object, or a specific version, is deleted |
| `s3:ObjectRemoved:DeleteMarkerCreated` | A delete on a versioned bucket creates a delete marker |
| `s3:LifecycleExpiration:Delete` | A [lifecycle](/docs/s3/lifecycle/) rule expires an object |
| `s3:LifecycleExpiration:DeleteMarkerCreated` | A lifecycle rule expires an object on a versioned bucket |

`s3:ObjectCreated:*`, `s3:ObjectRemoved:*` and `s3:LifecycleExpiration:*` match every event of their family. Any other event name gets `400 InvalidArgument`.

## What the webhook receives

Hangar sends one `POST` per event and matching rule, with `Content-Type: application/json` and `Authorization: Bearer <auth_token>` when a token is set. The body uses the AWS S3 event format:

```json
{
  "Records": [
    {
      "eventVersion": "2.1",
      "eventSource": "aws:s3",
      "awsRegion": "us-east-1",
      "eventTime": "2026-11-29T10:30:00.123Z",
      "eventName": "ObjectCreated:Put",
      "userIdentity": { "principalId": "AKIAEXAMPLE" },
      "requestParameters": { "sourceIPAddress": "203.0.113.7" },
      "responseElements": { "x-amz-request-id": "1a2b3c4d5e6f7081", "x-amz-id-2": "1a2b3c4d5e6f7081" },
      "s3": {
        "s3SchemaVersion": "1.0",
        "configurationId": "new-images",
        "bucket": { "name": "photos", "ownerIdentity": { "principalId": "" }, "arn": "arn:aws:s3:::photos" },
        "object": { "key": "uploads/red+flower.jpg", "size": 48213, "eTag": "9b2cf535f27731c974343645a3985328", "versionId": "...", "sequencer": "000000000000002A" }
      }
    }
  ]
}
```

- `awsRegion` is `[s3] region`.
- `principalId` is the access key that made the request, empty for anonymous requests and lifecycle expirations.
- `requestParameters` and `responseElements` are left out when the event has no client request behind it, such as a lifecycle expiration.
- `key` is URL-encoded as on AWS S3: a space becomes `+`, `/` stays as is.
- `size` and `eTag` are sent for created objects only. `versionId` is sent on versioned buckets.
- `sequencer` grows with every event, so you can order or deduplicate events by comparing it as a string.

## Delivery

- Hangar records the event together with the write itself. An acknowledged write always has its event, and a failed write never has one, even across a crash or restart.
- Delivery is at least once. A `2xx` answer counts as delivered. Connection errors, no answer within 10 seconds, `401`, `403`, `408`, `429`, `3xx` and `5xx` answers are retried with a backoff that doubles from 1 second up to 5 minutes. Other `4xx` answers will not change on retry: the event is dropped, counted in `dropped` with the answer in `last_error`, and the next events are sent. Make your receiver idempotent and deduplicate on `sequencer` if a repeat matters.
- Events of one bucket reach a target in the order they happened. Different buckets are delivered in parallel, up to `[notify] concurrency` requests per target.
- Each target is delivered on its own: a target that is down does not hold back the other targets or replication.
- Delivery pauses while the server is refusing uploads with `503 SlowDown`, and resumes when the load drops.
- On shutdown, events not yet delivered are kept and sent after the next start.
- A bucket without notification rules records nothing and costs nothing.

## Watch delivery

`GET /admin/notify/status` returns one entry per target:

```json
{
  "targets": [
    {
      "id": "audit",
      "backlog": 12,
      "oldest_pending_seconds": 3.4,
      "delivered": 5120,
      "dropped": 0,
      "last_error": "webhook audit answered 503 Service Unavailable",
      "last_error_at": "2026-11-29T10:31:02Z"
    }
  ]
}
```

`backlog` counts the events the target has not processed yet, `delivered` and `dropped` count since the server started. With [metrics](/docs/operate/metrics/#notifications) on, the same backlog and age are published as `hangar_notify_backlog` and `hangar_notify_oldest_pending_seconds`.

## Limits

- Webhooks are the only destination. There is no SQS, SNS, Lambda, Kafka or EventBridge target.
- Targets are set in `config.toml` and need a restart to change. Removing a target drops the events still waiting for it.
- A target keeps at most `queue_limit` waiting events (100,000 by default), also while it is down. Past that, the oldest are dropped and counted in `dropped`.
- Only the events in the table above are sent. Tagging, ACL, restore and replication events are not.
- `GET` returns the queue ARN as `arn:hangar:sqs::<target-id>:webhook`, without the region you may have put in it.
- In [cluster mode](/docs/cluster/overview/), each node sends the events of the writes it handled, using its own `config.toml` targets. The order guarantee holds per node.

Next: expire objects automatically with [Lifecycle](/docs/s3/lifecycle/).
