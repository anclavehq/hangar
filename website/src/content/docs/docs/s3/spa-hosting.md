---
title: Host a single-page app
description: Serve a single-page app from a Hangar bucket on its own host name, with client-side routing and CORS for API calls.
---

This guide takes you from an empty server to a single-page app (SPA) served at `https://myapp.example.com`, with unknown paths handed to the app's router and signed uploads from the app to a second bucket.

At the end:

- `https://myapp.example.com/` serves `index.html`.
- `https://myapp.example.com/assets/app.js` serves the bundle.
- `https://myapp.example.com/settings/profile`, which is not a key, serves `index.html` with status `404`, and the app's router renders the page.
- The app can send signed requests to the `uploads` bucket at `https://uploads.example.com`.

## 1. Enable virtual-host addressing

In `config.toml`:

```toml
[s3]
enabled           = true
bind_addr         = ":9000"
virtual_host_base = "example.com"
```

With this base, any request whose `Host` ends in `.example.com` is routed to the bucket named by the first label. Point only the site host names at Hangar:

```
myapp.example.com    CNAME  hangar.internal.
uploads.example.com  CNAME  hangar.internal.
```

Your S3 clients must then reach Hangar through a host that is not under `.example.com`, such as `hangar.internal`, otherwise Hangar reads that host as a bucket name too. For HTTPS, get a certificate for the site host names: see [TLS and reverse proxy](/docs/deploy/tls/). Details are on [Virtual-host addressing](/docs/s3/virtual-host/).

## 2. Create the buckets

```sh
hangar bucket create --public myapp
hangar bucket create uploads
```

The site bucket name is the first label of its host name, so it must be a valid DNS label: lowercase letters, digits and hyphens.

## 3. Turn on website hosting

```sh
hangar bucket website set --index index.html --error index.html myapp
```

Setting the error document to `index.html` is what makes client-side routing work: a request for any missing key returns the app shell with status `404`, and the router takes over. See [Static website hosting](/docs/s3/website/) for the full serving rules.

Use routes without a trailing slash. A path ending in `/`, such as `/settings/`, looks for `settings/index.html` and answers `404 NoSuchKey` when that key does not exist, without falling back to the app shell.

## 4. Allow the app to call the uploads bucket

The app runs on `https://myapp.example.com` and sends requests to `https://uploads.example.com`, so the `uploads` bucket needs a CORS rule for the app's origin:

```sh
cat > cors.json <<'EOF'
{
  "rules": [{
    "allowed_origins": ["https://myapp.example.com"],
    "allowed_methods": ["GET", "PUT", "POST", "DELETE", "HEAD"],
    "allowed_headers": ["*"],
    "expose_headers": ["ETag", "x-amz-version-id"],
    "max_age_seconds": 3600
  }]
}
EOF
hangar bucket cors set --file cors.json uploads
```

See [CORS](/docs/s3/cors/) for the rule fields.

## 5. Upload the build

Upload path-style through the S3 endpoint:

```sh
aws --endpoint-url http://hangar.internal:9000 s3 sync ./dist/ s3://myapp/
```

Hangar stores the `Content-Type` your client sends. The AWS CLI guesses it from the file extension, so HTML, CSS and JavaScript render in the browser.

## 6. Optional: keep access logs

```sh
hangar bucket create myapp-logs
hangar bucket logging set --target-bucket myapp-logs --target-prefix access/ myapp
```

Hangar writes the requests to `myapp` as text objects under `access/` in `myapp-logs`. See [Bucket access logging](/docs/s3/bucket-logging/).

To delete log objects after 30 days:

```sh
cat > expire-logs.json <<'EOF'
{ "rules": [{ "enabled": true, "prefix": "access/", "expiration_days": 30 }] }
EOF
hangar bucket lifecycle set --file expire-logs.json myapp-logs
```

See [Lifecycle](/docs/s3/lifecycle/).

## Check the result

```sh
curl -i https://myapp.example.com/                    # 200, index.html
curl -i https://myapp.example.com/assets/app.js       # 200, the bundle
curl -i https://myapp.example.com/settings/profile    # 404, index.html as the body
curl -i -X OPTIONS https://uploads.example.com/photo.jpg \
     -H 'Origin: https://myapp.example.com' \
     -H 'Access-Control-Request-Method: PUT'          # 200 with Access-Control-Allow-* headers
```

Next: read what each log line contains on [Bucket access logging](/docs/s3/bucket-logging/).
