#!/usr/bin/env bash
# Builds the submission: dist/kv-leaderboard.zip with only what the professor
# needs (README, MANIFEST, Linux binaries, source without tests).
# Runs the tests first and checks that MANIFEST.txt lists exactly the files in the zip.
#
# Usage: scripts/make_zip.sh
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$REPO"

echo "== Checks"
go vet ./...
go test -count=1 ./... >/dev/null
echo "vet and tests passed"

stage=$(mktemp -d)
out="$stage/kv-leaderboard"
mkdir -p "$out/bin"

echo "== Building Linux x86-64 binaries"
for name in kvserver kvbench; do
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$out/bin/$name" "./cmd/$name"
done

echo "== Copying source"
cp README.md MANIFEST.txt go.mod "$out/"
git ls-files cmd internal | grep -v '_test\.go$' | while read -r f; do
  mkdir -p "$out/$(dirname "$f")"
  cp "$f" "$out/$f"
done

echo "== Checking MANIFEST.txt"
(cd "$out" && find . -type f | sed 's|^\./||' | sort) >"$stage/files"
awk '{print $1}' MANIFEST.txt | sort >"$stage/listed"
if ! diff -u "$stage/listed" "$stage/files"; then
  echo "error: MANIFEST.txt doesn't match the files above (- listed only, + in zip only)" >&2
  exit 1
fi
echo "MANIFEST.txt lists all $(wc -l <"$stage/files" | tr -d ' ') files"

mkdir -p dist
rm -f dist/kv-leaderboard.zip
(cd "$stage" && zip -qr -X "$REPO/dist/kv-leaderboard.zip" kv-leaderboard)
rm -rf "$stage"
echo "== Built dist/kv-leaderboard.zip ($(du -h dist/kv-leaderboard.zip | cut -f1))"
unzip -l dist/kv-leaderboard.zip
