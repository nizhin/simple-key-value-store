#!/usr/bin/env bash
# Runs the benchmark at several connection counts against 3 running nodes and
# saves every result to a CSV file. Run it on the client machine.
#
# Usage: ./sweep.sh NODE1 NODE2 NODE3 [CONNS...]
#   ./sweep.sh 192.168.0.13 192.168.0.14 192.168.0.15
#   ./sweep.sh 192.168.0.13 192.168.0.14 192.168.0.15 256 384 512 768
#   RUNS=1 ./sweep.sh ...        (repeat count, default 3)
# A node without a port uses 7001.
set -euo pipefail
cd "$(dirname "$0")"

if [ $# -lt 3 ]; then
  sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
fi
with_port() { case $1 in *:*) echo "$1" ;; *) echo "$1:7001" ;; esac; }
NODES="$(with_port "$1"),$(with_port "$2"),$(with_port "$3")"
shift 3
CONNS=${*:-"1 3 8 16 32 64 128 256 512 1024 2048"}
RUNS=${RUNS:-3}
CSV=${CSV:-results-$(hostname)-$(date +%Y%m%d-%H%M%S).csv}

threads=$(nproc 2>/dev/null || sysctl -n hw.ncpu)
echo "client $(hostname): $threads CPU threads, load: $(uptime | sed 's/.*load average[s]*: //')"
echo "nodes: $NODES"
echo "columns: phase conns ops errors time(s) throughput(ops/s) avg(ms) p50(ms) p99(ms) p99.9(ms)"
for run in $(seq "$RUNS"); do
  for c in $CONNS; do
    # Scale the request count with the connection count, so every run lasts
    # a few seconds: long enough to measure, short enough to sweep quickly.
    ops=$((c * 10000))
    [ "$ops" -lt 200000 ] && ops=200000
    [ "$ops" -gt 10000000 ] && ops=10000000
    echo "== run $run/$RUNS: $c connections, $ops requests per phase"
    # kvbench exits non-zero if any request failed; the sweep then stops so it's noticed.
    ./kvbench -nodes "$NODES" -conns "$c" -ops "$ops" -csv "$CSV" | grep -E '^(TOTAL|Error|First)'
  done
done
echo
echo "All results saved to $(pwd)/$CSV"
