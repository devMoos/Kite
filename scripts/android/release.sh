#!/usr/bin/env bash
# Builds the Android app for a release, signs it and attaches it to the
# GitHub release of that tag. Run by the android job of release.yml.
#
#   scripts/android/release.sh v0.3.54
#
# ANDROID_SIGNING_KEY and ANDROID_SIGNING_CERT hold the release key (see
# docs/ANDROID.md). When they are empty the app is signed with the build
# machine's debug key and attached as kite-android-debug.apk: it works, but
# the next release will not install over it.
set -euo pipefail
tag="$1"
mkdir -p dist

if [ -z "${ANDROID_SIGNING_KEY:-}" ] || [ -z "${ANDROID_SIGNING_CERT:-}" ]; then
  echo "no signing key in the repository secrets: building the debug-signed app"
  gradle -p android --no-daemon assembleDebug -PkiteVersion="$tag"
  cp android/app/build/outputs/apk/debug/app-debug.apk dist/kite-android-debug.apk
  out=dist/kite-android-debug.apk
else
  gradle -p android --no-daemon assembleRelease -PkiteVersion="$tag"
  tools="$(ls -d "$ANDROID_HOME"/build-tools/* | sort -V | tail -1)"
  keys="$(mktemp -d)"
  trap 'rm -rf "$keys"' EXIT
  printf '%s' "$ANDROID_SIGNING_KEY" | base64 -d > "$keys/key.pk8"
  printf '%s' "$ANDROID_SIGNING_CERT" | base64 -d > "$keys/cert.pem"
  "$tools/zipalign" -f -p 4 android/app/build/outputs/apk/release/app-release-unsigned.apk dist/aligned.apk
  "$tools/apksigner" sign --key "$keys/key.pk8" --cert "$keys/cert.pem" --out dist/kite-android.apk dist/aligned.apk
  "$tools/apksigner" verify --print-certs dist/kite-android.apk | grep -i "SHA-256"
  rm -f dist/aligned.apk dist/*.idsig
  out=dist/kite-android.apk
fi

# its line in the release's checksums.txt, next to every other file
gh release download "$tag" --pattern checksums.txt --dir dist --clobber
name="$(basename "$out")"
grep -v "  $name\$" dist/checksums.txt > dist/checksums.new || true
(cd dist && sha256sum "$name") >> dist/checksums.new
mv dist/checksums.new dist/checksums.txt
gh release upload "$tag" "$out" dist/checksums.txt --clobber
echo "attached $name to $tag"
