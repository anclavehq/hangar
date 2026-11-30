#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="${OUT:-$ROOT/docs/bench/$(date +%Y%m%d-%H%M%S)}"
WARP="${WARP:-warp}"
RUSTFS_IMAGE="${RUSTFS_IMAGE:-rustfs/rustfs:1.0.7}"
MINIO_VERSION="${MINIO_VERSION:-RELEASE.2025-10-15T17-29-55Z}"
MINIO_IMAGE="${MINIO_IMAGE:-minio:bench}"
AWS_CLI_IMAGE="${AWS_CLI_IMAGE:-amazon/aws-cli:2.27.0}"
HANGAR_IMAGE="${HANGAR_IMAGE:-hangar:bench}"
BUSYBOX_IMAGE="${BUSYBOX_IMAGE:-busybox:1.37.0-musl}"
DURATION="${DURATION:-5s}"
ROUNDS="${ROUNDS:-3}"
CPUS="${CPUS:-2}"
MEMORY="${MEMORY:-2g}"
TARGETS="${TARGETS:-hangar rustfs minio}"
DISK_DEVICE="${DISK_DEVICE:-/dev/vdb}"
DISK_BPS="${DISK_BPS:-}"
DISK_IOPS="${DISK_IOPS:-}"
THROTTLE_ARGS=()
if [[ -n "$DISK_BPS" ]]; then
  THROTTLE_ARGS+=(--device-read-bps "$DISK_DEVICE:$DISK_BPS" --device-write-bps "$DISK_DEVICE:$DISK_BPS")
fi
if [[ -n "$DISK_IOPS" ]]; then
  THROTTLE_ARGS+=(--device-read-iops "$DISK_DEVICE:$DISK_IOPS" --device-write-iops "$DISK_DEVICE:$DISK_IOPS")
fi
ACCESS_KEY="benchaccesskey"
SECRET_KEY="$(openssl rand -hex 20)"
HANGAR_ADMIN_TOKEN="$(openssl rand -hex 24)"
API_PORT=19180
declare -A S3_PORTS=([hangar]=19100 [rustfs]=19200 [minio]=19300)
DISK_UNIQUE_FILES="${DISK_UNIQUE_FILES:-16}"
DISK_FILE_MIB="${DISK_FILE_MIB:-16}"
DISK_COPIES="${DISK_COPIES:-4}"
declare -A ACCESS_KEYS=()
declare -A SECRET_KEYS=()

WORKLOADS=(
  "put 4KiB 32 0"
  "get 4KiB 32 2500"
  "put 1MiB 16 0"
  "get 1MiB 16 500"
  "put 64MiB 4 0"
  "get 64MiB 4 40"
  "list 1KiB 8 10000"
)

mkdir -p "$OUT"
command -v "$WARP" >/dev/null || { echo "warp not found, set WARP=/path/to/warp" >&2; exit 1; }

if [[ "$(uname)" == "Darwin" && -z "${BENCH_CAFFEINATED:-}" ]]; then
  BENCH_CAFFEINATED=1 exec caffeinate -dimsu "$0" "$@"
fi

record_host() {
  {
    echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "rounds: $ROUNDS"
    echo "duration: $DURATION"
    echo "load: $(uptime | sed 's/.*load averages*: //')"
    if command -v pmset >/dev/null; then
      echo "power: $(pmset -g batt | head -1 | sed "s/Now drawing from //; s/'//g")"
      echo "low_power_mode: $(pmset -g | awk '$1 == "lowpowermode" { print $2 }')"
    fi
    echo "docker_cpus: $(docker info --format '{{.NCPU}}')"
    echo "limits: cpus=$CPUS memory=$MEMORY disk_bps=${DISK_BPS:-none} disk_iops=${DISK_IOPS:-none}"
  } >"$OUT/host.txt"
}

warn_noisy_host() {
  if grep -q 'power: Battery' "$OUT/host.txt" || grep -q 'low_power_mode: 1' "$OUT/host.txt"; then
    echo "warning: host on battery or low power mode, results will be noisy" >&2
  fi
}

cleanup() {
  docker unpause bench-hangar bench-rustfs bench-minio >/dev/null 2>&1 || true
  docker rm -f bench-hangar bench-rustfs bench-minio >/dev/null 2>&1 || true
  docker volume rm -f bench-hangar-data bench-rustfs-data bench-minio-data bench-tools bench-dataset >/dev/null 2>&1 || true
}

prepare_bench_tools() {
  docker volume create bench-tools >/dev/null
  docker run --rm -v bench-tools:/tools "$BUSYBOX_IMAGE" cp /bin/busybox /tools/busybox
}

HANGAR_IMAGE_BUILT=""
trap cleanup EXIT

wait_for_port() {
  local url="$1" start end
  start=$(python3 -c 'import time; print(time.time())')
  for _ in $(seq 1 300); do
    if curl -s -o /dev/null --max-time 1 "$url"; then
      end=$(python3 -c 'import time; print(time.time())')
      python3 -c "print(round($end - $start, 2))"
      return 0
    fi
    sleep 0.1
  done
  echo "timeout waiting for $url" >&2
  return 1
}

memory_mib() {
  docker stats --no-stream --format '{{.MemUsage}}' "$1" | awk '{print $1}' | python3 -c '
import sys, re
v = sys.stdin.read().strip()
m = re.match(r"([\d.]+)([KMG]i?B)", v)
units = {"KiB": 1/1024, "MiB": 1, "GiB": 1024, "KB": 1/1024, "MB": 1, "GB": 1024}
print(round(float(m.group(1)) * units[m.group(2)], 1) if m else "n/a")'
}

anon_memory_mib() {
  docker exec "$1" /bench-tools/busybox cat /sys/fs/cgroup/memory.stat | LC_ALL=C awk '$1 == "anon" { printf "%.1f\n", $2 / 1048576 }'
}

workload_selected() {
  [[ -z "${WORKLOADS_FILTER:-}" || " $WORKLOADS_FILTER " == *" $1 "* ]]
}

start_hangar() {
  local platform
  platform="$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}')"
  if [[ -z "$HANGAR_IMAGE_BUILT" ]]; then
    docker build -q -t "$HANGAR_IMAGE" \
      --build-arg BUILDPLATFORM="$platform" \
      --build-arg TARGETOS="${platform%/*}" --build-arg TARGETARCH="${platform#*/}" \
      "$ROOT" >/dev/null
    HANGAR_IMAGE_BUILT=1
  fi
  docker volume create bench-hangar-data >/dev/null

  local config
  config=$(cat <<EOF
data_directory = "/data/store"
${HANGAR_PPROF:+pprof = true}

[api]
bind_addr = "0.0.0.0:8080"
admin_token = "$HANGAR_ADMIN_TOKEN"

[storage]
chunk_size = 4194304
enable_compression = true

[garbage_collection]
interval_hours = 24

[s3]
enabled = true
bind_addr = "0.0.0.0:9000"
region = "us-east-1"
EOF
)
  docker run -i --rm -v bench-hangar-data:/data "$BUSYBOX_IMAGE" \
    sh -c "cat > /data/config.toml && chown 10001:10001 /data /data/config.toml" <<<"$config"

  docker run -d --name bench-hangar --cpus "$CPUS" --memory "$MEMORY" ${THROTTLE_ARGS[@]+"${THROTTLE_ARGS[@]}"} \
    ${HANGAR_GOMEMLIMIT:+-e GOMEMLIMIT="$HANGAR_GOMEMLIMIT"} \
    -p "127.0.0.1:${S3_PORTS[hangar]}:9000" -p "127.0.0.1:$API_PORT:8080" \
    -v bench-hangar-data:/data -v bench-tools:/bench-tools:ro "$HANGAR_IMAGE" server -c /data/config.toml >/dev/null
  wait_for_port "http://127.0.0.1:$API_PORT/healthz" >"$TARGET_OUT/hangar.startup"

  local key_json
  key_json=$(curl -fsS -X POST -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" -H "Content-Type: application/json" \
    "http://127.0.0.1:$API_PORT/admin/s3keys" -d '{"permissions":["read","write","delete","admin"]}')
  ACCESS_KEYS[hangar]=$(printf '%s' "$key_json" | sed -n 's/.*"access_key_id":"\([^"]*\)".*/\1/p')
  SECRET_KEYS[hangar]=$(printf '%s' "$key_json" | sed -n 's/.*"secret_key":"\([^"]*\)".*/\1/p')
  docker image inspect "$HANGAR_IMAGE" --format '{{.Size}}' >"$OUT/hangar.image"
}

start_rustfs() {
  docker volume create bench-rustfs-data >/dev/null
  docker run -d --name bench-rustfs --cpus "$CPUS" --memory "$MEMORY" ${THROTTLE_ARGS[@]+"${THROTTLE_ARGS[@]}"} \
    -p "127.0.0.1:${S3_PORTS[rustfs]}:9000" \
    -e RUSTFS_ACCESS_KEY="$ACCESS_KEY" -e RUSTFS_SECRET_KEY="$SECRET_KEY" \
    -v bench-rustfs-data:/data -v bench-tools:/bench-tools:ro "$RUSTFS_IMAGE" >/dev/null
  wait_for_port "http://127.0.0.1:${S3_PORTS[rustfs]}/" >"$TARGET_OUT/rustfs.startup"
  ACCESS_KEYS[rustfs]="$ACCESS_KEY"
  SECRET_KEYS[rustfs]="$SECRET_KEY"
  docker image inspect "$RUSTFS_IMAGE" --format '{{.Size}}' >"$OUT/rustfs.image"
}

MINIO_IMAGE_BUILT=""

start_minio() {
  if [[ -z "$MINIO_IMAGE_BUILT" ]]; then
    docker build -q -t "$MINIO_IMAGE" --build-arg MINIO_VERSION="$MINIO_VERSION" \
      -f "$ROOT/tools/bench/minio.Dockerfile" "$ROOT/tools/bench" >/dev/null
    MINIO_IMAGE_BUILT=1
  fi
  docker volume create bench-minio-data >/dev/null
  docker run -d --name bench-minio --cpus "$CPUS" --memory "$MEMORY" ${THROTTLE_ARGS[@]+"${THROTTLE_ARGS[@]}"} \
    -p "127.0.0.1:${S3_PORTS[minio]}:9000" \
    -e MINIO_ROOT_USER="$ACCESS_KEY" -e MINIO_ROOT_PASSWORD="$SECRET_KEY" \
    -v bench-minio-data:/data -v bench-tools:/bench-tools:ro "$MINIO_IMAGE" >/dev/null
  wait_for_port "http://127.0.0.1:${S3_PORTS[minio]}/minio/health/live" >"$TARGET_OUT/minio.startup"
  ACCESS_KEYS[minio]="$ACCESS_KEY"
  SECRET_KEYS[minio]="$SECRET_KEY"
  docker image inspect "$MINIO_IMAGE" --format '{{.Size}}' >"$OUT/minio.image"
}

run_workload() {
  local target="$1" op="$2" size="$3" concurrency="$4" objects="$5"
  local name="$target-$op-$size" peak=0 sampler

  (
    while true; do
      memory_mib "bench-$target" >>"$ROUND_OUT/$name.mem" 2>/dev/null || true
      anon_memory_mib "bench-$target" >>"$ROUND_OUT/$name.anon" 2>/dev/null || true
      sleep 2
    done
  ) &
  sampler=$!

  local extra=()
  if [[ "$objects" != "0" ]]; then
    extra+=(--objects "$objects")
  fi
  if [[ "$op" != "list" ]]; then
    extra+=(--noprefix)
  fi
  if [[ "$op" == "put" ]]; then
    extra+=(--noclear)
  fi
  if [[ "$op" == "get" ]]; then
    extra+=(--noclear)
    if [[ -n "${PREPARED[$target-$size]:-}" ]]; then
      extra+=(--list-existing)
    fi
    PREPARED[$target-$size]=1
  fi

  "$WARP" "$op" --host "127.0.0.1:${S3_PORTS[$target]}" --access-key "${ACCESS_KEYS[$target]}" --secret-key "${SECRET_KEYS[$target]}" \
    --bucket "bench-$op-$(echo "$size" | tr '[:upper:]' '[:lower:]')" --obj.size "$size" \
    --concurrent "$concurrency" --duration "$DURATION" --lookup path \
    --benchdata "$ROUND_OUT/$name" "${extra[@]}" >"$ROUND_OUT/$name.txt" 2>&1 || echo "warp $name failed" >&2

  kill "$sampler" 2>/dev/null || true
  wait "$sampler" 2>/dev/null || true
}

declare -A PREPARED=()

pause_target() {
  docker pause "bench-$1" >/dev/null
}

resume_target() {
  docker unpause "bench-$1" >/dev/null
}

start_target() {
  local target="$1"

  "start_$target"
  sleep 3
  memory_mib "bench-$target" >"$TARGET_OUT/$target.idle-mem"
  anon_memory_mib "bench-$target" >"$TARGET_OUT/$target.idle-anon"
  pause_target "$target"
}

ordered_targets() {
  local turn="$1"
  if (( turn % 2 == 0 )); then
    echo "$TARGETS" | awk '{ for (i = NF; i > 0; i--) printf "%s ", $i }'
  else
    echo "$TARGETS"
  fi
}

record_state() {
  local dir="$1" target
  for target in $TARGETS; do
    docker inspect -f '{{.State.OOMKilled}} restarts={{.RestartCount}} running={{.State.Running}}' "bench-$target" >"$dir/$target.state" 2>/dev/null || echo "missing" >"$dir/$target.state"
  done
}

record_host
warn_noisy_host

turn=0
for round in $(seq 1 "$ROUNDS"); do
  ROUND_OUT="$OUT/r$round"
  TARGET_OUT="$ROUND_OUT"
  mkdir -p "$ROUND_OUT"

  cleanup
  prepare_bench_tools
  PREPARED=()
  for target in $TARGETS; do
    start_target "$target"
  done

  for w in "${WORKLOADS[@]}"; do
    read -r op size concurrency objects <<<"$w"
    workload_selected "$op-$size" || continue

    turn=$((turn + 1))
    for target in $(ordered_targets "$turn"); do
      echo "$(date +%s) round $round/$ROUNDS: $op-$size on $target" >&2
      resume_target "$target"
      run_workload "$target" "$op" "$size" "$concurrency" "$objects"
      pause_target "$target"
    done
  done

  record_state "$ROUND_OUT"
done

record_state "$OUT"

volume_kib() {
  docker run --rm -v "bench-$1-data:/data:ro" "$BUSYBOX_IMAGE" du -sk /data | awk '{print $1}'
}

prepare_disk_dataset() {
  docker volume create bench-dataset >/dev/null
  docker run --rm -v bench-dataset:/dataset "$BUSYBOX_IMAGE" sh -c "
    for i in \$(seq 1 $DISK_UNIQUE_FILES); do
      dd if=/dev/urandom of=/dataset/file-\$i bs=1048576 count=$DISK_FILE_MIB 2>/dev/null
    done"
}

upload_disk_dataset() {
  local target="$1"
  docker run --rm --network host -v bench-dataset:/dataset:ro \
    -e AWS_ACCESS_KEY_ID="${ACCESS_KEYS[$target]}" -e AWS_SECRET_ACCESS_KEY="${SECRET_KEYS[$target]}" \
    -e AWS_DEFAULT_REGION=us-east-1 --entrypoint sh "$AWS_CLI_IMAGE" -c "
      endpoint=http://127.0.0.1:${S3_PORTS[$target]}
      aws --endpoint-url \$endpoint s3 mb s3://bench-disk >/dev/null
      for copy in \$(seq 1 $DISK_COPIES); do
        aws --endpoint-url \$endpoint s3 cp --recursive --only-show-errors /dataset s3://bench-disk/copy-\$copy/
      done"
}

measure_disk() {
  local disk_out="$OUT/disk" target before
  mkdir -p "$disk_out"
  TARGET_OUT="$disk_out"
  echo "$DISK_UNIQUE_FILES files x $DISK_FILE_MIB MiB random, uploaded $DISK_COPIES times" >"$disk_out/dataset.txt"

  cleanup
  prepare_bench_tools
  prepare_disk_dataset
  for target in $TARGETS; do
    start_target "$target"
  done

  for target in $TARGETS; do
    echo "$(date +%s) disk: uploading dataset to $target" >&2
    resume_target "$target"
    before=$(volume_kib "$target")
    if upload_disk_dataset "$target"; then
      sleep 10
      echo $(( $(volume_kib "$target") - before )) >"$disk_out/$target.kib"
    else
      echo "disk upload to $target failed" >&2
    fi
    pause_target "$target"
  done

  docker volume rm -f bench-dataset >/dev/null
}

if [[ -z "${SKIP_DISK:-}" ]]; then
  measure_disk || echo "disk measurement failed, summary keeps the throughput results" >&2
fi

python3 "$ROOT/tools/bench/summarize.py" "$OUT" | tee "$OUT/summary.md"
