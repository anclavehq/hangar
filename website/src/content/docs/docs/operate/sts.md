---
title: Temporary credentials and OIDC sign-in
description: Let people sign in through Keycloak, Entra ID, Okta or Google and get short-lived S3 credentials, or let a user assume a role, with STS.
---

This page shows you how to turn on STS, let the users of your identity provider exchange their login token for short-lived S3 credentials, and how Hangar decides what those credentials can do.

STS issues **temporary credentials**: an access key ID, a secret key and a session token that stop working after 15 minutes to 12 hours. Nothing long-lived is handed to a person or a CI job. Two calls issue them, on the S3 listener, in the AWS wire format:

- `AssumeRoleWithWebIdentity`: the caller presents the token its OpenID Connect provider issued (Keycloak, Entra ID, Okta, Google) and gets the credentials of a role the token qualifies for. No Hangar access key is involved: the token is the credential.
- `AssumeRole`: an [IAM user](/docs/operate/iam/) signs the call with its own access key and gets the credentials of a role that trusts that user.

`GetCallerIdentity` tells any signed caller which identity its credentials stand for, see [Check who you are](#check-who-you-are).

STS is off by default. Nothing runs, no provider is contacted and `POST /` answers `404` until you set `[sts] enabled = true`.

## Concepts

- A **role** has a name, [identity policies](/docs/operate/iam/#policy-documents) (the same documents as for users and groups), a maximum session length (900 to 43200 seconds, 3600 by default) and a **trust** list.
- The **trust** list says who may assume the role. A role without trust entries cannot be assumed. An entry is one of:
  - `{"type": "user", "name": "alice"}`: the IAM user `alice` may call `AssumeRole`.
  - `{"type": "oidc", "provider": "keycloak", "claims": {"groups": ["dev", "ops"]}}`: a token issued by the configured provider `keycloak` may be exchanged when **every** listed claim matches one of its allowed values. A claim whose value in the token is an array matches if any element matches. An `oidc` entry needs at least one claim: an entry without `claims` is refused, because it would trust every token of the provider. Pin each role to claims such as `sub`, `email`, `groups` or a tenant. Values are compared exactly: there are no wildcards or prefixes.
- A **provider** is operator configuration in `[[sts.oidc]]`, not something the admin API creates, so that only the person who runs the server decides which issuers to believe.
- A **session** is what `AssumeRole*` returns. What it can do is the policies of its role, narrowed by an optional **session policy** sent with the call: the session may do only what both allow, and a `Deny` in either wins.

## Enable STS and add a provider

```toml
[sts]
enabled = true

[[sts.oidc]]
name      = "keycloak"
issuer    = "https://sso.example.com/realms/acme"
audiences = ["hangar"]
```

Restart the server. The full list of keys is in [Configuration](/docs/configure/configuration/#sts); `hangar config check` validates them. The rules:

- `issuer` and `jwks_url` use `https`. `http` is accepted for `localhost`, `127.0.0.0/8` and `::1` only.
- `name` is unique. `audiences` lists the values of the `aud` claim you accept, at least one.
- `jwks_url` is optional. Left empty, Hangar reads the signing keys location from `<issuer>/.well-known/openid-configuration`, and the document must name the same issuer and a `jwks_uri` on the same scheme and host as the issuer. A provider whose keys live on another host (Google, for instance, serves them from `www.googleapis.com`) needs `jwks_url` set explicitly: that is the operator saying which address to trust.
- STS needs `[security] master_key`: session secrets are replicated to the other nodes, so the server refuses to start with `enabled = true` and no master key. Without a master key, Hangar still stores the secrets of access keys unencrypted, with a warning; sessions never are. If a secret cannot be sealed, the call fails with `500 InternalFailure` and nothing is stored.
- `algorithms` defaults to `RS256`, `ES256` and `EdDSA`. `none` and HMAC algorithms are never accepted.

Hangar calls the provider only when it needs its signing keys: at the first token, when a token names a key it does not know, and once an hour to refresh. It never fetches more than once per minute per provider, so tokens with made-up key IDs cannot make it hammer your provider. If a refresh fails, the keys it already has keep working.

## Example: sign in with Keycloak

The goal: members of the Keycloak group `analysts` can read the bucket `reports` for up to an hour, with no access key to hand out.

### In Keycloak

1. In the realm `acme`, create a client `hangar` (OpenID Connect). A confidential client with the standard flow serves a web app; the `aws` CLI example below uses the resource owner password grant, to keep the demonstration short.
2. Make the token carry the audience `hangar`: on the client scope of the client, add an **Audience** mapper with the included client audience `hangar`, added to the access token and the ID token.
3. Make the token carry the groups: add a **Group Membership** mapper with the token claim name `groups` and **Full group path** off. A user in the group `analysts` then gets `"groups": ["analysts"]`.

The `iss` claim is `https://sso.example.com/realms/acme`: that is the `issuer` to configure. Check it with `curl https://sso.example.com/realms/acme/.well-known/openid-configuration`.

### In Hangar

Write the policy to `reports-read.json`:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::reports" },
    { "Effect": "Allow", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::reports/*" }
  ]
}
```

Write the trust to `trust.json`:

```json
[
  {
    "type": "oidc",
    "provider": "keycloak",
    "claims": { "groups": ["analysts"] }
  }
]
```

Create the role:

```bash
hangar iam policy create reports-read -f reports-read.json
hangar iam role create analysts --max-session-seconds 3600
hangar iam role attach-policy analysts reports-read
hangar iam role set-trust analysts -f trust.json
```

### Get credentials

Obtain a token from Keycloak, then exchange it. Send the token in the request body, as the AWS tools do: `WebIdentityToken` and `Policy` in the query string are refused with `400 ValidationError`, so that they stay out of proxy and access logs. The role ARN is `arn:hangar:iam:::role/<name>`; `arn:aws:iam:::role/<name>` and `arn:aws:iam::<account>:role/<name>` are accepted too, so tools that build the ARN themselves work.

```bash
TOKEN=$(curl -s https://sso.example.com/realms/acme/protocol/openid-connect/token \
  -d grant_type=password -d client_id=hangar -d client_secret="$CLIENT_SECRET" \
  -d username=alice -d password="$PASSWORD" | jq -r .access_token)

aws sts assume-role-with-web-identity \
  --endpoint-url https://s3.example.com \
  --role-arn arn:hangar:iam:::role/analysts \
  --role-session-name alice \
  --web-identity-token "$TOKEN"
```

The endpoint is the same URL as the S3 API. The answer holds `AccessKeyId`, `SecretAccessKey`, `SessionToken` and `Expiration`. Use them like any S3 credentials, with the token:

```bash
export AWS_ACCESS_KEY_ID=HSTS...
export AWS_SECRET_ACCESS_KEY=...
export AWS_SESSION_TOKEN=...
aws s3 ls s3://reports --endpoint-url https://s3.example.com
```

### Let the AWS CLI do it

An AWS CLI profile can exchange a token file by itself and renew the credentials when they expire. Put the token in a file your login flow keeps fresh, and point the profile at it:

```ini
[profile hangar]
role_arn = arn:hangar:iam:::role/analysts
role_session_name = alice
web_identity_token_file = /home/alice/.hangar-token
region = us-east-1
services = hangar

[services hangar]
sts =
  endpoint_url = https://s3.example.com
s3 =
  endpoint_url = https://s3.example.com
```

Then `aws --profile hangar s3 ls s3://reports` exchanges the token and lists the bucket.

## Other providers

| Provider | `issuer` | `audiences` | Claims to match |
|---|---|---|---|
| Keycloak | `https://<host>/realms/<realm>` | The audience you map, such as the client ID | `groups` with a Group Membership mapper, or `realm_access`-style roles mapped to a flat claim |
| Entra ID | `https://login.microsoftonline.com/<tenant-id>/v2.0` for v2.0 tokens | The application (client) ID | `groups` (object IDs of the groups, after you add the groups claim to the app), `roles` (app roles), `tid`, `oid` |
| Okta | `https://<org>.okta.com/oauth2/<authorization-server-id>`, `https://<org>.okta.com/oauth2/default` for the default server | The audience set on that authorization server | `groups` (add a groups claim to the authorization server), `email` |
| Google | `https://accounts.google.com`, with `jwks_url = "https://www.googleapis.com/oauth2/v3/certs"` | The OAuth client ID | `email`, `hd` (the Workspace domain), `sub` |

### Provider notes

- **Entra ID.** Only v2.0 tokens have an `iss` ending in `/v2.0`; v1.0 tokens carry another issuer. Decode a real token and copy its `iss` and `aud` into the configuration. In v2.0 tokens `aud` is always the client ID of the API.
- **Entra ID groups.** `groups` holds object IDs, not group names, so the trust lists IDs. A user in more than 200 groups gets no `groups` claim at all: Entra replaces it with an overage claim (`_claim_names`) pointing to Microsoft Graph, which Hangar does not follow. Such a user matches no `groups` entry. Match app `roles` instead.
- **Okta.** Use a custom authorization server, such as `default`. Tokens from the org authorization server (issuer `https://<org>.okta.com`) are meant for Okta itself, not for third parties, so do not configure that issuer.
- **Google.** The signing keys live on `www.googleapis.com`, not on the issuer host, so `jwks_url` must be set: Hangar refuses keys that discovery points to on another host.

The `iss` claim of the tokens must equal `issuer` character for character, a trailing slash included. Match on claims the provider controls and the user cannot change (a group, a tenant, a verified domain). Match `email` only when the provider verifies it.

## Let an IAM user assume a role

For a user that already has an access key, `AssumeRole` swaps it for credentials that expire, with the permissions of a role:

```bash
hangar iam role set-trust deployers -f trust-alice.json   # [{"type":"user","name":"alice"}]

aws sts assume-role \
  --endpoint-url https://s3.example.com \
  --role-arn arn:hangar:iam:::role/deployers \
  --role-session-name alice-deploy
```

Run it with the access key of the user `alice`; the AWS tools sign STS calls for the service name `sts`, which Hangar accepts on this endpoint and nowhere else. Legacy access keys and session credentials cannot call `AssumeRole`.

## Check who you are

`GetCallerIdentity` answers which identity signed the call. Any access key can call it: a legacy key, the key of an IAM user or session credentials. No permission is needed, and it says nothing about other identities.

```bash
aws sts get-caller-identity --endpoint-url https://s3.example.com
```

```json
{
    "UserId": "HSTSABCDEFGHIJKLMNOP:alice-deploy",
    "Account": "",
    "Arn": "arn:hangar:sts:::assumed-role/deployers/alice-deploy"
}
```

| Caller | `UserId` | `Arn` |
|---|---|---|
| Legacy access key | The access key ID | `arn:hangar:iam:::key/<access-key-id>` |
| IAM user key | The user name | `arn:hangar:iam:::user/<name>` |
| Session | `<access-key-id>:<session-name>`, the `AssumedRoleId` that `AssumeRole*` returned | `arn:hangar:sts:::assumed-role/<role>/<session-name>` |

`Account` is always empty: a Hangar server is a single account, and every Hangar ARN leaves the account field empty.

The call is signed for the service `sts`, like `AssumeRole`. Unsigned and presigned requests are refused with `400 IncompleteSignature`. Session credentials need their token, with the same errors as S3 requests: `400 InvalidToken` for a missing or wrong token, `400 ExpiredToken` for an expired session. A disabled IAM user, and the sessions it obtained, get `403 AccessDenied`. The call is not written to the audit log.

## Narrow a session

`AssumeRole` and `AssumeRoleWithWebIdentity` take an optional `Policy`: an identity policy document of up to 2048 bytes. The session can do only what the role policies **and** the session policy allow, and an explicit `Deny` in either refuses the request. A session policy never adds a permission the role lacks.

```bash
aws sts assume-role-with-web-identity ... \
  --policy '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::reports/2026/*"}]}'
```

`DurationSeconds` sets the session length, 900 seconds up to the maximum of the role. Without it, a session lasts an hour, or the maximum of the role if that is shorter.

## How a session is decided

A request signed with session credentials must carry the session token: the `X-Amz-Security-Token` header, signed like the other `x-amz-*` headers, or the `X-Amz-Security-Token` query parameter of a presigned URL, or the `x-amz-security-token` field of a browser POST upload form. A wrong or missing token is refused with `400 InvalidToken`; an expired session with `400 ExpiredToken`. A legacy or user key that carries a token is refused too.

STS responses carry `Cache-Control: no-store` and `Pragma: no-cache`.

The request is then decided exactly as for a [user key](/docs/operate/iam/#how-access-is-decided): the policies of the role, narrowed by the session policy, and the bucket policy, with the same rules for `Deny`, `CopyObject`, `DeleteObjects`, browser uploads and multipart uploads. In a [bucket policy](/docs/s3/bucket-policies/) the principal of a session is its access key ID, as for any key. The role ARN is not accepted as a principal.

When the session policy does not allow a request, the bucket policy is consulted, as for a user key. A bucket policy that allows `Principal: "*"` therefore grants the session what it grants anyone, even an action the session policy leaves out. That is anonymous access, not an escalation. To keep a session out of a public path, put an explicit `Deny` in the session policy: it wins over the role policies and the bucket policy.

Changes apply on the next request:

- Deleting a role ends its sessions.
- Deleting an IAM user also removes it from the trust list of every role, so a user created later under the same name does not inherit the access.
- Disabling or deleting the IAM user that called `AssumeRole` ends its sessions (re-enabling the user makes them valid again until they expire). Sessions obtained with a web identity do not depend on any user.
- Changing the policies of a role changes what its live sessions can do. Removing a trust entry does not end sessions already issued, and a lower `max_session_seconds` does not shorten them.
- A session does not follow the life of the token it came from: it lasts for the duration you asked for.

### What sessions cannot do

Like user keys, sessions never get the operations reserved to `admin` and `replication` keys: setting or deleting a bucket policy or a Public Access Block, bypassing Governance-mode retention, writing replicas. They cannot call `AssumeRole`, and they never reach the admin API or `hangar iam`.

## List and revoke sessions

```bash
hangar iam session list
hangar iam session revoke HSTSABCDEFGHIJKLMNOP
```

The list shows the access key ID, the role, the session name, who obtained it (the user, or the provider and the subject of the token) and the expiry. It never shows a secret or a token. A revoked session stops working at once. Expired sessions are removed by a sweeper that runs only while sessions exist.

## How tokens are validated

Hangar accepts a token only if all of this holds:

- It is three base64url segments and at most 8 KiB.
- Its `alg` is in the `algorithms` list of the provider and is `RS256`, `ES256` or `EdDSA`. The key type must match the algorithm.
- Its `kid` names a signing key of the provider. An unknown `kid` makes Hangar re-read the key set, at most once per minute.
- The signature verifies.
- `iss` equals the configured `issuer`; `aud`, a string or an array, contains one of the configured `audiences`; `sub` is present.
- `exp` is present and not past, with 60 seconds of leeway; `nbf` and `iat`, when present, are not in the future beyond that leeway.

Keys are fetched over HTTPS with a 5 second timeout, a 1 MiB cap and redirects only within the same host. Every STS call is limited per client IP address, whatever its headers, and failed calls are limited more strictly, see [`[sts]`](/docs/configure/configuration/#sts). A request body is limited to 32 KiB. Tokens, secrets and session tokens are never logged or written to the audit log.

## Audit

Every issuance and every refusal is an `sts.assume_role` or `sts.assume_role_with_web_identity` event in the [audit log](/docs/operate/audit/): the role, the session name, the access key ID, and for a web identity the provider, the subject and the claims that matched. The requests are not authenticated yet when they are refused, so a role or session name that is not valid is recorded by its length only, and every other field is cut at 256 bytes. Role and session changes are `iam.role.*` and `iam.session.revoke`. Bucket changes made through the S3 API with a session carry `extra.role` and `extra.session`.

## Limits

- `AssumeRole`, `AssumeRoleWithWebIdentity`, `GetCallerIdentity` and nothing else: `GetSessionToken` and `AssumeRoleWithSAML` answer `400 InvalidAction`. SigV2 stays unsupported.
- The STS endpoint is `POST /` on the S3 listener, not a regional endpoint. Behind a reverse proxy that rewrites paths, the signature of `AssumeRole` is checked against the path the server receives, as for S3 requests.
- A session is limited to 12 hours and a session policy to 2048 bytes. A role has at most 1000 live sessions: past that, `AssumeRole*` answers `400 LimitExceeded` until some expire or are revoked.
- Sessions already issued outlive a change of trust or of `max_session_seconds`, and there is no bulk revoke by subject: list the sessions and revoke them one by one. A session created at the instant its role is deleted is refused, never stored without a role.
- A call that names an unknown role, a role without web identity trust or a token that does not meet the trust answers the same `403 AccessDenied`, after the token was validated; only token problems have their own error.
- A role cannot be assumed by chaining: sessions cannot call `AssumeRole`.
- The role ARN is not usable as a principal in a bucket policy, and the `aws:userid`, `aws:PrincipalTag` and `sts:` condition keys are not available.
- In a [cluster](/docs/cluster/setup/), roles and sessions are copied to every node in order, deletions included, as access keys are. A session revoked or a role deleted stays usable on a node that has not received the change yet: a restarted node pulls it before it serves again. Cluster mode is in beta.
- Tokens are validated with the standard library only, against the algorithms listed above. Providers that sign with other algorithms (`PS256`, `RS384`, ...) are not supported.
