---
title: Bucket policies
description: Grant or deny S3 actions per bucket with AWS-style JSON policies, and guard buckets against public access.
---

A bucket policy is a JSON document attached to a bucket that allows or denies S3 actions to anonymous clients or to specific S3 keys, optionally under conditions such as the client's IP address or HTTPS. Public Access Block settings stop a bucket from being opened to the public by mistake.

## How access is decided

For each request on a bucket with a policy, Hangar evaluates the policy before the request runs:

1. A matching `Deny` statement refuses the request with `403 AccessDenied`, whatever the key's permissions.
2. A matching `Allow` statement grants the request, even for an anonymous client or for a key that is not scoped to the bucket.
3. When no statement matches, the key's own permissions and bucket list decide, as without a policy.

A copy (`CopyObject`, `UploadPartCopy`) is decided twice. The destination bucket's policy decides the write. The source bucket's policy decides the read, as `s3:GetObject` (or `s3:GetObjectVersion` when the copy source names a `versionId`) on the source object: a `Deny` refuses the copy, an `Allow` grants it, and otherwise the key needs the `read` permission and the source bucket in its bucket list. An anonymous copy needs a public source bucket or a source policy that allows it.

`DeleteObjects` is decided per key, as `s3:DeleteObject` (or `s3:DeleteObjectVersion` when the entry has a `VersionId`) on each object: a key refused by the policy is reported with `AccessDenied` in the response errors while the others are deleted. A browser POST upload is decided as `s3:PutObject` on the object named by the form `key` field, for the S3 key that signed the form. Its object condition keys (`s3:x-amz-server-side-encryption`, `s3:x-amz-server-side-encryption-aws-kms-key-id`, `s3:x-amz-acl`, `s3:x-amz-storage-class`, the `s3:object-lock-*` keys and `s3:RequestObjectTagKeys` from the `tagging` field) are read from the form fields, and a form field wins over a header of the same name.

Setting or deleting a bucket policy or a Public Access Block configuration needs an S3 key with the `admin` permission and the bucket in its bucket list. A policy cannot grant these actions to another key or to anonymous clients. A key with the `admin` permission can always read, replace and delete the policy of a bucket, so a policy that denies everything cannot lock you out.

## Set a policy

```bash
aws --endpoint-url https://s3.example.com s3api put-bucket-policy \
  --bucket site --policy file://policy.json
```

or with the CLI, which goes through the admin API:

```bash
hangar bucket policy set site -f policy.json
hangar bucket policy get site
hangar bucket policy delete site
```

This policy makes every object of `site` readable by anyone, and refuses uploads that are not sent over HTTPS:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "PublicRead",
      "Effect": "Allow",
      "Principal": "*",
      "Action": "s3:GetObject",
      "Resource": "arn:aws:s3:::site/*"
    },
    {
      "Sid": "HttpsOnlyUploads",
      "Effect": "Deny",
      "Principal": "*",
      "Action": "s3:PutObject",
      "Resource": "arn:aws:s3:::site/*",
      "Condition": { "Bool": { "aws:SecureTransport": "false" } }
    }
  ]
}
```

`GetBucketPolicyStatus` reports whether the policy grants public access.

## Policy language

| Element | Supported values |
|---|---|
| `Version` | `2012-10-17` or `2008-10-17` |
| `Effect` | `Allow`, `Deny` |
| `Principal` / `NotPrincipal` | `"*"`, `{"AWS": "*"}`, or `{"AWS": [...]}` listing S3 access key IDs, either bare or as `arn:aws:iam::<account>:user/<access-key-id>` |
| `Action` / `NotAction` | `s3:` actions with `*` and `?` wildcards, or `*` |
| `Resource` / `NotResource` | `arn:aws:s3:::<bucket>` and `arn:aws:s3:::<bucket>/<key pattern>`, inside the policy's own bucket |
| `Condition` | `String*`, `Arn*`, `Numeric*`, `Date*`, `Bool`, `IpAddress`, `NotIpAddress` and `Null`, with `IfExists`, `ForAnyValue:` and `ForAllValues:` |

Condition keys: `aws:SourceIp`, `aws:SecureTransport`, `aws:Referer`, `aws:UserAgent`, `aws:CurrentTime`, `aws:EpochTime`, `aws:PrincipalType`, `s3:prefix`, `s3:delimiter`, `s3:max-keys`, `s3:VersionId`, `s3:x-amz-server-side-encryption`, `s3:x-amz-server-side-encryption-aws-kms-key-id`, `s3:x-amz-acl`, `s3:x-amz-content-sha256`, `s3:x-amz-copy-source`, `s3:x-amz-metadata-directive`, `s3:x-amz-storage-class`, `s3:object-lock-mode`, `s3:object-lock-retain-until-date`, `s3:object-lock-legal-hold`, `s3:RequestObjectTagKeys`, `s3:signatureversion` and `s3:authType`. A key absent from the request makes a condition false, except with `IfExists`, `Null` and negated operators such as `StringNotEquals`, as on AWS.

A policy is at most 20 KiB. A document that does not follow these rules is refused with `400 MalformedPolicy`.

Behind a reverse proxy, `aws:SourceIp` is the proxy's address and `aws:SecureTransport` reflects the connection to Hangar, unless the proxy is listed in `[api] trusted_proxies`: then both come from its `X-Forwarded-For` and `X-Forwarded-Proto` headers. See [TLS and reverse proxy](/docs/deploy/tls/#what-changes-behind-a-proxy).

## Public Access Block

| Setting | Effect |
|---|---|
| `BlockPublicAcls` | Refuses making the bucket public (the bucket `public` flag). |
| `IgnorePublicAcls` | Anonymous reads no longer use the bucket `public` flag. |
| `BlockPublicPolicy` | Refuses a policy that grants access to everyone, with `403 AccessDenied`. |
| `RestrictPublicBuckets` | Anonymous requests no longer use `Allow` statements of a public policy. |

```bash
aws --endpoint-url https://s3.example.com s3api put-public-access-block --bucket site \
  --public-access-block-configuration BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
```

or `hangar bucket public-access-block set site --block-public-policy --restrict-public-buckets`. A setting you do not pass keeps its current value; pass `--block-public-policy=false` to turn one off.

A policy is public when an `Allow` statement applies to everyone (`"*"` or `NotPrincipal`) and none of its conditions limits callers to known sources, as on AWS. An `IpAddress` condition on `aws:SourceIp` limits callers only when every block is at least `/8` for IPv4 and `/32` for IPv6, so `0.0.0.0/0`, `::/0` or `10.0.0.0/7` still make the policy public. `NotIpAddress`, `IfExists` conditions on other keys and values containing `*` or `?` never limit callers.

## Limits

- Principals are S3 access keys. There are no users, roles or accounts, so IAM identity policies, `aws:PrincipalArn`-based account checks and cross-account grants do not apply.
- Policies apply to the S3 API. The admin API on port 8080 is governed by the admin token only.
- Public Access Block is per bucket. There is no server-wide setting.

Next: encrypt objects at rest with [Encryption](/docs/s3/encryption/).
