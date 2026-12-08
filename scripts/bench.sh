#!/usr/bin/env bash
# Runs the benchmark client against nodes that are already running.
#
# Usage: scripts/bench.sh HOST1 HOST2 HOST3 [kvbench flags...]
#   scripts/bench.sh 10.0.0.11 10.0.0.12 10.0.0.13
#   scripts/bench.sh 10.0.0.11 10.0.0.12 10.0.0.13 -conns 128 -ops 2000000
# A host without a port uses 7001. Run `scripts/bench.sh -h` for kvbench's flags.
set -euo pipefail
source "$(dirname "$0")/lib.sh"

nodes=()
while [ $# -gt 0 ] && [ "${1#-}" = "$1" ]; do # leading arguments that don't start with "-"
  nodes+=("$(with_port "$1")")
  shift
done

bench=$(find_bin kvbench)
if [ ${#nodes[@]} -eq 0 ]; then
  if [ $# -eq 0 ]; then
    echo "usage: scripts/bench.sh HOST1 HOST2 HOST3 [kvbench flags...]" >&2
    exit 2
  fi
  exec "$bench" "$@" # flags only, e.g. -h
fi
joined=$(IFS=,; echo "${nodes[*]}")
exec "$bench" -nodes "$joined" "$@"
