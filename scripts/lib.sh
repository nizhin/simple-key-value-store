# Shared helpers for the scripts in this folder. Sourced, not run directly.

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# platform prints this machine's OS and CPU type in Go's naming, e.g. linux-amd64.
platform() {
  local os arch
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) arch=$(uname -m) ;;
  esac
  echo "$os-$arch"
}

# find_bin NAME prints the path of a runnable kvserver or kvbench:
#   - if Go is installed, builds it from source into bin/ (so it always
#     matches the code; Go's build cache makes this take about a second);
#   - otherwise uses the prebuilt binary in dist/<os>-<arch>/.
find_bin() {
  local name=$1
  if command -v go >/dev/null 2>&1; then
    (cd "$REPO" && go build -o "bin/$name" "./cmd/$name") >&2 || return 1
    echo "$REPO/bin/$name"
    return
  fi
  local prebuilt="$REPO/dist/$(platform)/$name"
  if [ -x "$prebuilt" ]; then
    echo "$prebuilt"
    return
  fi
  echo "error: Go isn't installed and there is no prebuilt $name for $(platform) in dist/" >&2
  return 1
}

# with_port HOST prints HOST:7001 unless HOST already has a port.
with_port() {
  case $1 in
    *:*) echo "$1" ;;
    *) echo "$1:7001" ;;
  esac
}
