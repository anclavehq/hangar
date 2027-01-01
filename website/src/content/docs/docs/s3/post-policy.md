---
title: Browser direct uploads (POST policy)
description: Let browsers upload files straight to a bucket with an HTML form signed by your backend.
---

A POST policy lets a browser upload a file directly to Hangar without sending the bytes through your backend. Your backend signs a short-lived policy that says what may be uploaded, and the browser posts a `multipart/form-data` form to the bucket URL.

## How it works

1. Your backend writes a JSON policy with an `expiration` and a list of `conditions`.
2. It base64-encodes the policy and signs it with SigV4 using an S3 key's secret.
3. It hands the form fields to the browser: `key`, `policy`, `x-amz-algorithm`, `x-amz-credential`, `x-amz-date`, `x-amz-signature`, and any field the policy requires.
4. The browser posts those fields plus the file to `POST /:bucket` on the S3 port.

The S3 key that signs the policy needs the `write` permission and access to the bucket.

## Build the form with an SDK

AWS SDK for Go v2 builds the policy and the fields for you:

```go
cli := s3.NewFromConfig(cfg, func(o *s3.Options) {
	o.BaseEndpoint = aws.String("http://127.0.0.1:9000")
	o.UsePathStyle = true
})

presigner := s3.NewPresignClient(cli)
post, err := presigner.PresignPostObject(ctx, &s3.PutObjectInput{
	Bucket: aws.String("photos"),
	Key:    aws.String("uploads/${filename}"),
})
if err != nil {
	return err
}

// post.URL is the form action; post.Values are the hidden form fields.
```

Without `UsePathStyle`, the SDK builds a virtual-host URL, which needs [virtual-host addressing](/docs/s3/virtual-host/).

To test from a shell, send the fields with `curl`:

```bash
curl -i "http://127.0.0.1:9000/photos" \
  --form-string "key=uploads/\${filename}" \
  --form-string "policy=$POLICY" \
  --form-string "x-amz-algorithm=AWS4-HMAC-SHA256" \
  --form-string "x-amz-credential=$ACCESS_KEY/20261129/us-east-1/s3/aws4_request" \
  --form-string "x-amz-date=20261129T120000Z" \
  --form-string "x-amz-signature=$SIGNATURE" \
  -F "file=@photo.jpg"
```

## Form fields

| Field | Notes |
|---|---|
| `key` | Object key. `${filename}` is replaced by the uploaded file's name |
| `policy` | Base64-encoded JSON policy |
| `x-amz-algorithm` | Must be `AWS4-HMAC-SHA256` |
| `x-amz-credential` | `<access-key>/<yyyymmdd>/<region>/s3/aws4_request` |
| `x-amz-date` | Signing timestamp, `yyyymmddThhmmssZ`. Its date must match the date in `x-amz-credential` |
| `x-amz-signature` | Hex HMAC-SHA256 of the base64 policy, with the SigV4 signing key for the credential scope |
| `file` | The file, last in the form. The first field named `file` or carrying a file name is taken as the file |

Optional fields:

- `Content-Type`: stored as the object's content type. Without it, the file part's content type is used, then `application/octet-stream`.
- `Cache-Control`, `Content-Disposition`, `Content-Encoding`, `Content-Language`, `Expires` and `x-amz-meta-*`: stored like the matching `PutObject` headers.
- `success_action_status`: `201` returns `201 Created`. Any other value, or none, returns `204 No Content`.
- `success_action_redirect` (or the older `redirect`): an `http` or `https` URL. On success Hangar answers `303 See Other` with `Location` set to that URL plus the `bucket`, `key` and `etag` query parameters. The policy must have a condition on this field, or the upload is refused. A value that is not an absolute `http` or `https` URL is ignored and `success_action_status` applies.
- `x-amz-server-side-encryption`: `AES256` encrypts the object with [SSE-S3](/docs/s3/encryption/) and `aws:kms` with [SSE-KMS](/docs/s3/encryption/#sse-kms); the `x-amz-server-side-encryption-aws-kms-key-id`, `-context` and `-bucket-key-enabled` fields work as on `PutObject`.
- `x-amz-server-side-encryption-customer-algorithm`, `x-amz-server-side-encryption-customer-key` and `x-amz-server-side-encryption-customer-key-MD5`: encrypt the object with your own key ([SSE-C](/docs/s3/encryption/)), validated like the matching `PutObject` headers.
- `tagging`: an XML `Tagging` document, the same body as `PutObjectTagging`. It sets the object's [tags](/docs/s3/tagging/).
- `x-amz-object-lock-mode`, `x-amz-object-lock-retain-until-date` and `x-amz-object-lock-legal-hold`: set the object's retention and legal hold, as on `PutObject`. The bucket must have Object Lock enabled.

Without SSE fields, the [bucket default encryption](/docs/s3/bucket-encryption/) applies.

Field names are case-insensitive. When a field is sent twice, the first value counts.

Put the file last, as in S3: Hangar checks the signature and the policy before it reads the file, and ignores the fields that come after it. The fields before the file can take 64 KiB in total, and the file 5 GiB.

## Policy document

```json
{
  "expiration": "2026-12-01T00:00:00Z",
  "conditions": [
    {"bucket": "photos"},
    ["starts-with", "$key", "uploads/"],
    ["content-length-range", 0, 10485760]
  ]
}
```

`expiration` is required, in RFC 3339 format. Supported conditions:

- `{"<field>": "<value>"}`: the form field equals the value.
- `["eq", "$<field>", "<value>"]`: same, array form.
- `["starts-with", "$<field>", "<prefix>"]`: the form field starts with the prefix.
- `["content-length-range", <min>, <max>]`: the file size in bytes is within the bounds.

`$bucket` is the bucket in the URL and `$key` is the final key, after `${filename}` is replaced. An exact condition on `key` also matches when it equals the `key` template itself, so a policy with `{"key": "uploads/${filename}"}` accepts any file name under `uploads/`. Any other operator makes the upload fail.

## Responses

| Status | When |
|---|---|
| `204 No Content` | Upload stored (default) |
| `201 Created` | Upload stored and `success_action_status=201` |
| `303 See Other` | Upload stored and a valid `success_action_redirect` or `redirect` URL |
| `400 MalformedPOSTRequest` | A required field or the file is missing, or comes after the file |
| `400 MaxPostPreDataLengthExceeded` | The fields before the file exceed 64 KiB |
| `400 InvalidArgument` | Wrong algorithm, malformed credential, a service other than `s3`, an `x-amz-date` whose date differs from the credential date, or an invalid SSE or Object Lock field |
| `400 InvalidRequest` | Object Lock fields on a bucket without Object Lock |
| `400 MalformedXML` | The `tagging` field is not a valid `Tagging` document |
| `400 InvalidTag` | The tag set breaks the [tag limits](/docs/s3/tagging/) |
| `400 MalformedPolicy` | The policy is not valid base64 or JSON, or has no valid `expiration` |
| `403 InvalidAccessKeyId` | Unknown access key |
| `403 SignatureDoesNotMatch` | The signature does not match the policy |
| `403 AccessDenied` | The policy expired, a condition failed, the redirect field has no condition, or the key lacks `write` or bucket access |
| `404 NoSuchBucket` | The bucket does not exist |

Successful responses carry `ETag`, `Location` and, on versioned buckets, `x-amz-version-id`. If the bucket has a default Object Lock retention, it applies to the new object.

Next: build objects from existing data with [Multipart copy](/docs/s3/multipart-copy/).
