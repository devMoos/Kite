#!/usr/bin/env bash
# Writes cmd/kite/rsrc_windows_<arch>.syso: the icon, version information and
# manifest of kite.exe. Go links a .syso of the target's OS and architecture by
# itself. Needs llvm-windres (package llvm); without it nothing is written and
# the build goes on without resources.
#   scripts/windows/resources.sh <version> <arch: amd64|arm64>
set -euo pipefail
VERSION="${1:-dev}"
ARCH="${2:-amd64}"
HERE="$(cd "$(dirname "$0")" && pwd)"
OUT="$HERE/../../cmd/kite/rsrc_windows_${ARCH}.syso"
WINDRES="$(command -v llvm-windres || ls /usr/lib/llvm-*/bin/llvm-windres 2>/dev/null | sort -V | tail -n 1 || true)"
if [ -z "$WINDRES" ]; then
  echo "resources: no llvm-windres; kite.exe is built without icon and version" >&2
  exit 0
fi
case "$ARCH" in
  amd64) TARGET=x86_64-w64-mingw32 ;;
  arm64) TARGET=aarch64-w64-mingw32 ;;
  *) echo "resources: unknown arch $ARCH" >&2; exit 1 ;;
esac
# v1.2.3 (or 1.2.3-rc1) -> 1,2,3,0; anything else -> 0,0,0,0
NUM="$(printf '%s' "$VERSION" | sed -E 's/^v//; s/[^0-9.].*$//')"
IFS=. read -r MA MI PA _ <<< "${NUM}.0.0.0"
MA="${MA:-0}"; MI="${MI:-0}"; PA="${PA:-0}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
cp "$HERE/kite.ico" "$HERE/kite.manifest" "$TMP/"
cat > "$TMP/kite.rc" <<RC
#pragma code_page(65001)
1 ICON "kite.ico"
1 24 "kite.manifest"
1 VERSIONINFO
FILEVERSION ${MA},${MI},${PA},0
PRODUCTVERSION ${MA},${MI},${PA},0
FILEOS 0x40004
FILETYPE 0x1
BEGIN
  BLOCK "StringFileInfo"
  BEGIN
    BLOCK "040904B0"
    BEGIN
      VALUE "CompanyName", "devMoos"
      VALUE "FileDescription", "Kite agent runtime"
      VALUE "FileVersion", "${VERSION}"
      VALUE "InternalName", "kite"
      VALUE "LegalCopyright", "devMoos. Apache License 2.0"
      VALUE "OriginalFilename", "kite.exe"
      VALUE "ProductName", "Kite"
      VALUE "ProductVersion", "${VERSION}"
    END
  END
  BLOCK "VarFileInfo"
  BEGIN
    VALUE "Translation", 0x409, 1200
  END
END
RC
( cd "$TMP" && "$WINDRES" --target="$TARGET" -i kite.rc -o "$OUT" -O coff )
echo "resources: wrote $(basename "$OUT")" >&2
