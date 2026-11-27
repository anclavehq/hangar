#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
API_PORT="${API_PORT:-18080}"
S3_PORT="${S3_PORT:-19000}"
BUCKET="interop-bucket"
ADMIN_TOKEN="$(openssl rand -hex 24)"
SERVER_PID=""

cleanup() {
  if [[ -n "$SERVER_PID" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  if [[ "${KEEP_WORK:-0}" != "1" ]]; then
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

CGO_ENABLED=0 go build -C "$ROOT" -o "$WORK/hangar" .
go build -C "$ROOT/tools/s3interop" -o "$WORK/s3interop" .

cat >"$WORK/config.toml" <<EOF
data_directory = "$WORK/data"

[api]
bind_addr = "127.0.0.1:$API_PORT"
admin_token = "$ADMIN_TOKEN"

[storage]
chunk_size = 4194304
enable_compression = true

[garbage_collection]
interval_hours = 24

[security]
master_key_b64 = "$(openssl rand -base64 32)"

[s3]
enabled = true
bind_addr = "127.0.0.1:$S3_PORT"
region = "us-east-1"
EOF

"$WORK/hangar" server -c "$WORK/config.toml" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!

for _ in $(seq 1 50); do
  if curl -fsS "http://127.0.0.1:$API_PORT/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done

admin() {
  curl -fsS -X "$1" -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
    "http://127.0.0.1:$API_PORT$2" ${3:+-d "$3"}
}

admin PUT "/admin/buckets/$BUCKET" >/dev/null
KEY_JSON="$(admin POST /admin/s3keys '{"permissions":["read","write","delete","admin"]}')"
S3_AK="$(printf '%s' "$KEY_JSON" | sed -n 's/.*"access_key_id":"\([^"]*\)".*/\1/p')"
S3_SK="$(printf '%s' "$KEY_JSON" | sed -n 's/.*"secret_key":"\([^"]*\)".*/\1/p')"

if [[ -z "$S3_AK" || -z "$S3_SK" ]]; then
  echo "failed to create S3 key: $KEY_JSON" >&2
  exit 1
fi

S3_ENDPOINT="http://127.0.0.1:$S3_PORT" S3_BUCKET="$BUCKET" S3_AK="$S3_AK" S3_SK="$S3_SK" "$WORK/s3interop"
