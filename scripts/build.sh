#!/usr/bin/env bash
# Cross-compile Kite for Linux, Windows and macOS. Pure Go (no cgo), so no toolchains needed.
set -euo pipefail
VERSION="${1:-dev}"
COMMIT="${2:-unknown}"
# KITE_RELEASE_KEY: the public key `kite update --install` checks checksums.txt.sig with
LDFLAGS="-s -w -X github.com/devmoos/kite/internal/version.Version=${VERSION} -X github.com/devmoos/kite/internal/version.Commit=${COMMIT} -X github.com/devmoos/kite/internal/update.ReleaseKey=${KITE_RELEASE_KEY:-}"
mkdir -p dist
for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64; do
  os="${target%/*}"; arch="${target#*/}"
  ext=""; [ "$os" = "windows" ] && ext=".exe"
  out="dist/kite_${VERSION}_${os}_${arch}${ext}"
  echo "building $out"
  if [ "$os" = "windows" ]; then
    rm -f cmd/kite/rsrc_windows_*.syso
    ./scripts/windows/resources.sh "$VERSION" "$arch"
  fi
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/kite
  if [ "$os" = "windows" ]; then
    rm -f cmd/kite/rsrc_windows_*.syso
    # the same file under a name that does not change, for a download link
    # that always points at the latest release
    cp "$out" "dist/kite-windows-${arch}.exe"
  fi
done
( cd dist && sha256sum kite_* kite-windows-* > checksums.txt )
