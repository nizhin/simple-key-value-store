#!/usr/bin/env bash
# Runs the benchmark at several connection counts against 3 running nodes and
# saves every result to a CSV file. Run it on the client machine.
#
# Usage: ./sweep.sh NODE1 NODE2 NODE3 [CONNS...]
#   ./sweep.sh 192.168.0.13 192.168.0.14 192.168.0.15
#   ./sweep.sh 192.168.0.13 192.168.0.14 192.168.0.15 256 384 512 768
#   RUNS=1 DURATION=10s ./sweep.sh ...   (repeats, default 3; time per phase, default 5s)
#   MODE=goroutine ./sweep.sh ...        (label for the server mode the nodes run, default
#                                         epoll; goes into the file name, since kvbench can't tell)
# A node without a port uses 7001.
set -euo pipefail
cd "$(dirname "$0")"

if [ $# -lt 3 ]; then
  sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
fi
with_port() { case $1 in *:*) echo "$1" ;; *) echo "$1:7001" ;; esac; }
NODES="$(with_port "$1"),$(with_port "$2"),$(with_port "$3")"
shift 3
CONNS=${*:-"1 3 8 16 32 64 128 256 512 1024 2048"}
RUNS=${RUNS:-3}
DURATION=${DURATION:-5s}
MODE=${MODE:-epoll}
CSV=${CSV:-results-$(hostname)-$MODE-$(date +%Y%m%d-%H%M%S).csv}

threads=$(nproc 2>/dev/null || sysctl -n hw.ncpu)
echo "client $(hostname): $threads CPU threads, load: $(uptime | sed 's/.*load average[s]*: //')"
echo "nodes: $NODES (server mode: $MODE); $DURATION per phase (SET, then GET); $RUNS runs"
echo "columns: phase conns ops errors time(s) throughput(ops/s) avg(ms) p50(ms) p99(ms) p99.9(ms)"
for run in $(seq "$RUNS"); do
  for c in $CONNS; do
    echo "== run $run/$RUNS: $c connections"
    # kvbench exits non-zero if any request failed; the sweep then stops so it's noticed.
    ./kvbench -nodes "$NODES" -conns "$c" -duration "$DURATION" -csv "$CSV" | grep -E '^(TOTAL|Error|First)'
  done
done
echo
echo "All results saved to $(pwd)/$CSV"
