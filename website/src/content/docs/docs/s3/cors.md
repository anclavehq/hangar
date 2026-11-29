---
title: CORS
description: Let browser apps call the S3 API directly by giving a bucket CORS rules.
---

CORS rules on a bucket let a web app running on another origin read and write that bucket from the browser. Hangar answers preflight requests and adds the `Access-Control-*` headers to S3 responses according to the bucket's rules.

## Configure rules

Write the rules to a file:

```json
{
  "CORSRules": [
    {
      "ID": "spa",
      "AllowedOrigins": ["https://app.example.com", "https://*.preview.example.com"],
      "AllowedMethods": ["GET", "PUT"],
      "AllowedHeaders": ["*"],
      "ExposeHeaders": ["ETag"],
      "MaxAgeSeconds": 3600
    }
  ]
}
```

Then apply them:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-bucket-cors --bucket photos --cors-configuration file://cors.json

aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-bucket-cors --bucket photos

aws --endpoint-url http://127.0.0.1:9000 \
  s3api delete-bucket-cors --bucket photos
```

These map to `PUT`, `GET` and `DELETE` on `/:bucket?cors` with the standard `CORSConfiguration` XML (`CORSRule` with `ID`, `AllowedOrigin`, `AllowedMethod`, `AllowedHeader`, `ExposeHeader`, `MaxAgeSeconds`). A `PUT` replaces all rules. It returns `400 MalformedXML` when there is no rule or a rule lacks `AllowedOrigin` or `AllowedMethod`. `GET` on a bucket without rules returns `404 NoSuchCORSConfiguration`.

The `hangar` CLI uses the admin API and a JSON shape with snake_case fields:

```bash
cat > cors.json <<'EOF'
{"rules":[{"allowed_origins":["https://app.example.com"],"allowed_methods":["GET","PUT"],"allowed_headers":["*"],"expose_headers":["ETag"],"max_age_seconds":3600}]}
EOF

hangar bucket cors set --file cors.json photos
hangar bucket cors get photos
hangar bucket cors delete photos
```

## Matching

Rules are checked in order and the first rule that matches the origin, the method and every requested header wins.

- **Origin.** `*` matches any origin. A pattern with one `*`, such as `https://*.example.com`, matches any origin that starts with the part before the `*` and ends with the part after it, so it also matches `https://a.b.example.com`. Otherwise the origin must match exactly. Matching ignores case.
- **Method.** Compared to `AllowedMethod`, ignoring case.
- **Headers.** Each header in `Access-Control-Request-Headers` must match an `AllowedHeader`. `*` and single-`*` patterns such as `x-amz-*` work as for origins.

## Preflight

`OPTIONS /:bucket` and `OPTIONS /:bucket/<key>` answer preflight requests without a signature:

```bash
curl -i -X OPTIONS "http://127.0.0.1:9000/photos/avatar.png" \
  -H "Origin: https://app.example.com" \
  -H "Access-Control-Request-Method: PUT" \
  -H "Access-Control-Request-Headers: content-type"
```

- `200` with `Access-Control-Allow-Origin`, `Access-Control-Allow-Methods` (the rule's methods), `Access-Control-Allow-Headers` (the requested headers, only when the request lists some), `Vary: Origin, Access-Control-Request-Headers, Access-Control-Request-Method`, and `Access-Control-Expose-Headers` and `Access-Control-Max-Age` when the rule sets them.
- `400 BadRequest` when `Origin` is missing, or when `Access-Control-Request-Method` is missing or is not `GET`, `PUT`, `POST`, `DELETE` or `HEAD`.
- `403 AccessForbidden` when the bucket does not exist, has no CORS rules, or no rule matches.

Errors use the standard S3 XML error body, with the same messages as AWS S3.

## Responses to actual requests

On any other S3 request with an `Origin` header, if a rule matches the origin and method, the response gets the same headers except `Access-Control-Allow-Headers`. When no rule matches, the response carries no CORS headers.

## Origin and credentials

When the matching `AllowedOrigin` is `*`, `Access-Control-Allow-Origin` is `*` and no credentials header is sent. For any other matching origin, exact or with a `*` pattern, `Access-Control-Allow-Origin` echoes the request's origin and `Access-Control-Allow-Credentials: true` is sent, on preflight and on actual responses. To allow browser requests made with `credentials: "include"`, list the origins instead of using `*`.

The browser request itself must be authorised like any other S3 request: signed with SigV4, sent through a [presigned URL](/docs/reference/s3-compatibility/#presigned-urls), uploaded with a [POST policy](/docs/s3/post-policy/), or an anonymous read on a public bucket.

## Limits

- CORS applies to the S3 port only. The native HTTP API on port 8080 does not answer preflight requests or send CORS headers.
- Deleting a bucket deletes its CORS rules.

Next: control requests with ETags and dates in [Conditional requests](/docs/s3/conditional-requests/).
