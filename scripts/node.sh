#!/usr/bin/env bash
# Starts one KV node in the foreground. Run it once on each node machine.
#
# Usage: scripts/node.sh [ADDRESS] [kvserver flags...]
#   scripts/node.sh                   # port 7001 on all interfaces
#   scripts/node.sh :7002             # another port
#   scripts/node.sh 127.0.0.1:7001    # local connections only
# Stop it with Ctrl-C.
set -euo pipefail
source "$(dirname "$0")/lib.sh"

addr=${1:-:7001}
shift || true
server=$(find_bin kvserver)
# exec: the node replaces this shell, so Ctrl-C and `kill` reach it directly.
exec "$server" -addr "$addr" "$@"
