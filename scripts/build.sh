#!/usr/bin/env bash
# Build phs-player binaries.
#
#   scripts/build.sh                 # host binary into dist/
#   scripts/build.sh arm64           # Raspberry Pi binary
#   scripts/build.sh arm64 amd64     # both
#
# CGO is disabled everywhere: the SQLite driver is pure Go, so cross-compiling
# for the Pi needs no toolchain beyond Go itself.
set -euo pipefail

cd "$(dirname "$0")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
BUILD_DATE="${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
PKG="github.com/phs/phs-signage/player/internal/version"

LDFLAGS="-s -w"
LDFLAGS="$LDFLAGS -X ${PKG}.Version=${VERSION}"
LDFLAGS="$LDFLAGS -X ${PKG}.Commit=${COMMIT}"
LDFLAGS="$LDFLAGS -X ${PKG}.BuildDate=${BUILD_DATE}"

ARCHES=("$@")
if [ ${#ARCHES[@]} -eq 0 ]; then
  ARCHES=("$(go env GOARCH)")
fi

mkdir -p dist

for arch in "${ARCHES[@]}"; do
  out="dist/phs-player-linux-${arch}"
  echo "building ${out} (version ${VERSION})"
  CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go build -trimpath -ldflags "${LDFLAGS}" -o "${out}" ./player/cmd/phs-player
done

echo
ls -lh dist/
