#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OWN_WORK=0
if [[ -z "${WORK:-}" ]]; then
  WORK="$(mktemp -d)"
  OWN_WORK=1
fi
mkdir -p "$WORK"
LEGACY_TAG="${LEGACY_TAG:-v0.15.0}"
LEGACY_GOTOOLCHAIN="${LEGACY_GOTOOLCHAIN:-go1.25.13}"
LEGACY_SRC="$WORK/legacy-src"
STATUS=1

cleanup() {
  if [[ -d "$LEGACY_SRC" ]]; then
    git -C "$ROOT" worktree remove --force "$LEGACY_SRC" >/dev/null 2>&1 || true
  fi
  if [[ "$STATUS" == "0" && "$OWN_WORK" == "1" && "${KEEP_WORK:-0}" != "1" ]]; then
    rm -rf "$WORK"
  else
    echo "work directory kept at $WORK" >&2
  fi
}
trap cleanup EXIT

if [[ -z "${LEGACY_BIN:-}" ]]; then
  git -C "$ROOT" worktree add --detach "$LEGACY_SRC" "$LEGACY_TAG" >/dev/null
  GOTOOLCHAIN="$LEGACY_GOTOOLCHAIN" CGO_ENABLED=0 go build -C "$LEGACY_SRC" -o "$WORK/hangar-legacy" .
  LEGACY_BIN="$WORK/hangar-legacy"
fi

CGO_ENABLED=0 go build -C "$ROOT" -o "$WORK/hangar-head" .
go build -C "$ROOT/tools/upgradetest" -o "$WORK/upgradetest" .

set +e
"$WORK/upgradetest" -legacy-bin "$LEGACY_BIN" -head-bin "$WORK/hangar-head" -work "$WORK/run" "$@"
STATUS=$?
set -e
exit "$STATUS"
