#!/usr/bin/env sh
# Install the latest Kite release (Linux/macOS): curl -fsSL https://raw.githubusercontent.com/devmoos/kite/main/scripts/install.sh | sh
set -eu
REPO="devmoos/kite"
os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) echo "unsupported arch $arch"; exit 1 ;; esac
tag="$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1)"
[ -n "$tag" ] || { echo "no release found; build from source: go install github.com/$REPO/cmd/kite@latest"; exit 1; }
url="https://github.com/$REPO/releases/download/$tag/kite_${tag}_${os}_${arch}"
dest="${KITE_INSTALL_DIR:-$HOME/.local/bin}"
mkdir -p "$dest"
tmp="$(mktemp)"
curl -fsSL "$url" -o "$tmp"
curl -fsSL "https://github.com/$REPO/releases/download/$tag/checksums.txt" | grep "kite_${tag}_${os}_${arch}\$" | awk '{print $1"  '"$tmp"'"}' | sha256sum -c - >/dev/null
chmod +x "$tmp" && mv "$tmp" "$dest/kite"
echo "installed kite $tag to $dest/kite"
case ":$PATH:" in *":$dest:"*) ;; *) echo "add $dest to your PATH" ;; esac
