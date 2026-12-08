#!/usr/bin/env bash
# Runs the whole cluster on this one machine: starts 3 nodes on
# 127.0.0.1:7001-7003, runs the benchmark against them, then stops the nodes.
# For quick checks; the real setup runs each node on its own machine.
#
# Usage: scripts/local.sh [kvbench flags...]
#   scripts/local.sh
#   scripts/local.sh -conns 16 -ops 200000
#   PORTS="8001 8002 8003" scripts/local.sh
set -euo pipefail
source "$(dirname "$0")/lib.sh"

PORTS=${PORTS:-"7001 7002 7003"}
server=$(find_bin kvserver)
bench=$(find_bin kvbench)
logs=$(mktemp -d)
pids=()

stop_nodes() {
  if [ ${#pids[@]} -gt 0 ]; then
    kill "${pids[@]}" 2>/dev/null || true
    wait "${pids[@]}" 2>/dev/null || true
  fi
  rm -rf "$logs"
}
trap stop_nodes EXIT # also runs on Ctrl-C or if the benchmark fails

nodes=""
for port in $PORTS; do
  "$server" -addr "127.0.0.1:$port" >"$logs/$port.log" 2>&1 &
  pids+=($!)
  nodes+="127.0.0.1:$port,"
done

# Wait until every node prints "ready" (at most ~10 s each).
for port in $PORTS; do
  for _ in $(seq 100); do
    grep -q '^ready' "$logs/$port.log" && continue 2
    sleep 0.1
  done
  echo "error: node on port $port didn't start:" >&2
  cat "$logs/$port.log" >&2
  exit 1
done

"$bench" -nodes "${nodes%,}" "$@"
