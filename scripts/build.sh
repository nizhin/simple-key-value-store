#!/usr/bin/env bash
# Builds kvserver and kvbench for every common platform into dist/<os>-<arch>/,
# so they can run on machines without Go installed.
#
# Usage: scripts/build.sh
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$REPO"

TARGETS="linux/amd64 linux/arm64 darwin/arm64 darwin/amd64 windows/amd64"

for target in $TARGETS; do
  os=${target%/*} arch=${target#*/}
  ext=""
  [ "$os" = windows ] && ext=.exe
  for name in kvserver kvbench; do
    # CGO_ENABLED=0: a fully static binary that runs on any Linux distribution.
    # -trimpath and -s -w: no local file paths or debug symbols in the binary.
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch \
      go build -trimpath -ldflags="-s -w" -o "dist/$os-$arch/$name$ext" "./cmd/$name"
  done
  echo "built dist/$os-$arch/"
done
