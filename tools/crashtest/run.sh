#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OWN_WORK=0
if [[ -z "${WORK:-}" ]]; then
  WORK="$(mktemp -d)"
  OWN_WORK=1
fi
mkdir -p "$WORK"
STATUS=1

cleanup() {
  if [[ "$STATUS" == "0" && "$OWN_WORK" == "1" && "${KEEP_WORK:-0}" != "1" ]]; then
    rm -rf "$WORK"
  else
    echo "work directory kept at $WORK" >&2
  fi
}
trap cleanup EXIT

CGO_ENABLED=0 go build -C "$ROOT" -o "$WORK/hangar" .
go build -C "$ROOT/tools/crashtest" -o "$WORK/crashtest" .

set +e
"$WORK/crashtest" -bin "$WORK/hangar" -work "$WORK/run" "$@"
STATUS=$?
set -e
exit "$STATUS"
