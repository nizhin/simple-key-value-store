#!/usr/bin/env bash
# Packs everything needed to benchmark on the lab machines into one file,
# dist/lab-kit.tar.gz: Linux binaries of kvserver and kvbench, sweep.sh and
# README.txt (instructions). Nothing needs to be installed on the lab machines.
#
# Usage: scripts/lab_kit.sh [OS ARCH]     (default: linux amd64, the lab machines)
# On a lab machine: tar xzf lab-kit.tar.gz && cat lab-kit/README.txt
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$REPO"

os=${1:-linux}
arch=${2:-amd64}
work=$(mktemp -d)
kit="$work/lab-kit"
mkdir -p "$kit"
for name in kvserver kvbench; do
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w" -o "$kit/$name" "./cmd/$name"
done
cp scripts/lab/sweep.sh scripts/lab/README.txt "$kit/"
chmod +x "$kit/sweep.sh"

mkdir -p dist
out="dist/lab-kit-$os-$arch.tar.gz"
[ "$os-$arch" = linux-amd64 ] && out=dist/lab-kit.tar.gz
tar -C "$work" -czf "$out" lab-kit
rm -rf "$work"
echo "built $out ($(du -h "$out" | cut -f1))"
