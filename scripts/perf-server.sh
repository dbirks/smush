#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
command -v curl >/dev/null
command -v sqlite3 >/dev/null
work=$(mktemp -d)
pid=''
cleanup() { if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi; rm -rf "$work"; }
trap cleanup EXIT
CGO_ENABLED=0 go build -o "$work/smush" ./cmd/smush
# Probe distinct random ports. The server itself detects a bind race.
port=''
for candidate in $(shuf -i 9000-9998); do
  if ! (echo >"/dev/tcp/127.0.0.1/$candidate") 2>/dev/null && ! (echo >"/dev/tcp/127.0.0.1/$((candidate+1))") 2>/dev/null; then
    port=$candidate
    break
  fi
done
[[ -n "$port" ]] || { echo "no free ports found" >&2; exit 1; }
preview=$((port+1))
run_start() {
  local label=$1 start end status
  start=$(date +%s%N)
  "$work/smush" serve --data-dir "$work/home" --listen "127.0.0.1:$port" --preview-listen "127.0.0.1:$preview" --no-open >"$work/server.log" 2>&1 &
  pid=$!
  for ((i=0;i<1000;i++)); do
    status=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/healthz" || true)
    if [[ "$status" == 200 ]]; then
      end=$(date +%s%N)
      printf '%s startup_ms=%s\n' "$label" "$(((end-start)/1000000))"
      kill "$pid"; wait "$pid" || true; pid=''
      return
    fi
    if ! kill -0 "$pid" 2>/dev/null; then cat "$work/server.log" >&2; return 1; fi
    sleep 0.01
  done
  cat "$work/server.log" >&2
  return 1
}
run_start empty
sqlite3 "$work/home/data/smush.db" <<'SQL'
WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<50)
INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at)
SELECT 'perf-'||x,'perf-'||x,'perf-'||x,'perf-'||x,'active',strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now') FROM n;
SQL
run_start 50-apps
