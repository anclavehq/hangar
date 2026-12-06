---
title: Users, groups and policies
description: Give people and services named users with fine-grained identity policies, grouped and audited, instead of coarse access key permissions.
---

This page shows you how to create users and groups, write identity policies, issue access keys to users, and how Hangar decides a request made with such a key.

An [access key](/docs/configure/access/) created with `--perm` carries coarse permissions (`read`, `write`, `delete`, `admin`, `replication`) and an optional bucket list. That is enough for a service; it does not fit a company where each person or team needs its own access. IAM adds three things on top:

- A **user** has a name, can be disabled, and owns access keys.
- A **group** holds users. Every policy attached to a group applies to its members.
- An **identity policy** is a named JSON document in the AWS policy language that allows or denies S3 actions on resources. It is attached to users and to groups.

An access key issued to a user is a **user key**. Its rights come only from policies. Access keys created with `--perm` are **legacy keys** and work exactly as before: a user never changes them.

To give short-lived credentials to people who sign in through your identity provider, or to let a user take on a role for a while, use a **role** and [STS](/docs/operate/sts/). A role carries identity policies like a user does; a session assuming it is decided by the same rules as a user key.

## How access is decided

A request signed with a user key (a header signature, a presigned URL or a browser POST upload) is decided from three sources:

1. The identity policies of the user and of every group the user belongs to.
2. The bucket policy of the bucket, when it has one. Its `Principal` is matched against the access key ID, as for any key.
3. Nothing else: the permissions and bucket list of a user key are not used, and a user key never has the `admin` or `replication` permission.

The rule:

1. A user that is disabled, or no longer exists, is refused everything.
2. An explicit `Deny` in any identity policy or in the bucket policy refuses the request.
3. Otherwise the request is allowed if an identity policy allows it or the bucket policy allows it. Either one is enough.
4. Otherwise it is refused: access is denied unless something allows it.

If Hangar cannot load or parse the policies of the user, the request fails with `500 InternalError` and nothing is allowed. A policy that was valid when stored but is damaged later never narrows the set of policies silently.

Changes apply on the next request: attaching, detaching, disabling, deleting and group changes need no restart and no new key.

### Actions and resources

Each request is mapped to one S3 action and one resource, the same ones a [bucket policy](/docs/s3/bucket-policies/) sees:

| Request | Action | Resource |
|---|---|---|
| `ListBuckets` | `s3:ListAllMyBuckets` | `*` |
| `CreateBucket` | `s3:CreateBucket` | `arn:aws:s3:::bucket` |
| List a bucket, `HeadBucket` | `s3:ListBucket` | `arn:aws:s3:::bucket` |
| `GetObject`, `HeadObject` | `s3:GetObject` (`s3:GetObjectVersion` with a `versionId`) | `arn:aws:s3:::bucket/key` |
| `PutObject`, multipart upload | `s3:PutObject`, `s3:AbortMultipartUpload`, `s3:ListMultipartUploadParts` | `arn:aws:s3:::bucket/key` |
| `DeleteObject` | `s3:DeleteObject` (`s3:DeleteObjectVersion` with a `versionId`) | `arn:aws:s3:::bucket/key` |
| Bucket settings | `s3:GetBucketVersioning`, `s3:PutLifecycleConfiguration` and so on | `arn:aws:s3:::bucket` |

Two operations touch two places and are decided for each:

- `CopyObject` and `UploadPartCopy` need `s3:GetObject` on the source object and `s3:PutObject` on the destination object.
- `DeleteObjects` is decided per key, as `s3:DeleteObject` on each object. A key refused is reported with `AccessDenied` in the response; the others are deleted.
- A browser POST upload is decided as `s3:PutObject` on the object named by the form `key` field, for the user key that signed the form.

`ListBuckets` lists every bucket of the server to a user allowed `s3:ListAllMyBuckets`, as AWS does for an account. To keep bucket names private, do not grant it.

### Policy documents

An identity policy uses the language of bucket policies: `Version` `2012-10-17` or `2008-10-17`, `Statement` with `Effect`, `Action` or `NotAction`, `Resource` or `NotResource`, and `Condition` with the [same operators and keys](/docs/s3/bucket-policies/). Differences:

- A document with a `Principal` or `NotPrincipal` element is refused: the principal is the user it is attached to.
- `Resource` may be `*`, which matches every resource, including `ListBuckets`.
- A document is limited to 20 KiB.

Keys that name an identity, such as `aws:username`, are not available.

## Create a read-only user

This example gives `alice` read access to the bucket `photos` and nothing else.

Write the policy to `photos-read.json`:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::photos"
    },
    {
      "Effect": "Allow",
      "Action": "s3:GetObject",
      "Resource": "arn:aws:s3:::photos/*"
    }
  ]
}
```

Create the user and the policy, attach it, and issue a key:

```bash
hangar iam policy create photos-read -f photos-read.json
hangar iam user create alice
hangar iam user attach-policy alice photos-read
hangar access-key create --user alice
```

The last command prints the access key ID and the secret key once. With this key, `alice` can list and read `photos`. She cannot write to it, cannot read or list any other bucket, and cannot list the buckets of the server. To let her do that too, attach a policy with `s3:ListAllMyBuckets` on `*`.

To give the same access to a team, attach the policy to a group instead:

```bash
hangar iam group create analysts
hangar iam group attach-policy analysts photos-read
hangar iam group add-member analysts alice
```

To change what a policy allows, run `hangar iam policy update photos-read -f photos-read.json`. The new document applies to the next request of every user and group that carries the policy.

## Commands

All commands go through the [admin API](/docs/reference/http-api/#admin-iam-users-groups-and-policies). Names are 1 to 64 characters among letters, digits and `+ = , . @ _ -`.

| Command | What it does |
|---|---|
| `hangar iam user create <name>` | Create a user. It can do nothing until a policy is attached. |
| `hangar iam user list`, `get <name>` | Show users, their groups and their policies. |
| `hangar iam user disable <name>`, `enable <name>` | Refuse or allow every key of the user at once. |
| `hangar iam user delete <name>` | Delete the user **and its access keys**, end its sessions and remove it from the trust of every [role](/docs/operate/sts/). |
| `hangar iam user attach-policy <user> <policy>`, `detach-policy` | Attach or detach a policy. |
| `hangar iam group create <name>`, `list`, `get <name>`, `delete <name>` | Manage groups. Deleting a group ends the memberships, not the users. |
| `hangar iam group add-member <group> <user>`, `remove-member` | Change the members of a group. |
| `hangar iam group attach-policy <group> <policy>`, `detach-policy` | Attach or detach a policy of a group. |
| `hangar iam policy create <name> -f <file>` | Create a policy from a JSON document, or `-f -` for stdin. |
| `hangar iam policy update <name> -f <file>` | Replace the document of a policy. |
| `hangar iam policy list`, `get <name>`, `delete <name>` | Show policies. `get` prints the document. |
| `hangar access-key create --user <name>` | Issue a key to a user. `--perm` and `--bucket` do not apply. |

A policy that is still attached to a user, a group or a [role](/docs/operate/sts/) cannot be deleted: the command fails with a conflict until you detach it.

`hangar access-key list` shows the user of each key. A user key cannot be changed with `access-key update`; delete it and issue another one.

## What user keys cannot do

These operations stay reserved to legacy keys with the matching permission, because they change who can reach the data or move data between servers:

- Setting or deleting a [bucket policy](/docs/s3/bucket-policies/) or a Public Access Block (`admin`).
- Bypassing Governance-mode retention with `x-amz-bypass-governance-retention` (`admin`).
- Writing replicas with a source version ID (`replication`).

A user allowed `s3:PutBucketAcl` can still set the `public-read` canned ACL on a bucket, which the Public Access Block can forbid.

## Limits to know

- `ListBuckets` returns every bucket to a user allowed `s3:ListAllMyBuckets`, as AWS does. Deny that action to hide bucket names.
- `PutObject` is authorized as `s3:PutObject` only. Headers that set tags, an ACL, retention or encryption on upload are not checked against `s3:PutObjectTagging`, `s3:PutObjectAcl` or `s3:PutObjectRetention`.
- A request that names two subresources (`?tagging&retention`), or carries an empty `uploadId`, `versionId` or `partNumber`, is refused with `400`, so that the action a policy is checked against is always the action that runs.
- In a [cluster](/docs/cluster/setup/), changes to users, groups, policies and keys are copied to every node in order, deletions included. A disabled user stays able to act on a node that was unreachable when you disabled it, until that node receives the change: a restarted node pulls it before it serves again. Cluster mode is in beta.

## Audit

Every change made through the admin API goes to the [audit log](/docs/operate/audit/): `iam.user.*`, `iam.group.*`, `iam.policy.*`, `iam.role.*`, `iam.session.revoke` and `iam.user.key.create`. Bucket changes made through the S3 API with a user key carry the user name in the event's `extra.user` field; with a session key they carry `extra.role` and `extra.session`.

## Backup

Users, groups, policies and roles live in the metadata store, so [backups](/docs/operate/backup-restore/) include them and a restore brings them back with the access keys. Temporary credentials are in the store too: a restore brings back the sessions that had not expired when the backup was taken.
