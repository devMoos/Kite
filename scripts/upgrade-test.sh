#!/usr/bin/env bash
# Upgrade test: every released Kite makes a data directory, and the Kite that
# was just built has to open it, keep what was in it and pass its own checks.
#
#   scripts/upgrade-test.sh <path to the new kite binary> [tag ...]
#
# Without tags, every release of the repository is tried. Each old binary is
# downloaded from its release and checked against that release's
# checksums.txt before it runs.
set -euo pipefail

new="${1:?usage: upgrade-test.sh <new kite binary> [tag ...]}"
shift
new="$(cd "$(dirname "$new")" && pwd)/$(basename "$new")"
repo="${KITE_REPO:-devmoos/kite}"

case "$(uname -s)" in
  Linux) os=linux ext="" ;;
  Darwin) os=darwin ext="" ;;
  MINGW* | MSYS* | CYGWIN*) os=windows ext=".exe" ;;
  *) echo "unsupported system $(uname -s)" >&2; exit 2 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "unsupported machine $(uname -m)" >&2; exit 2 ;;
esac

auth=()
if [ -n "${GH_TOKEN:-}" ]; then auth=(-H "Authorization: Bearer $GH_TOKEN"); fi

tags=("$@")
if [ ${#tags[@]} -eq 0 ]; then
  # the list comes in pages of 100; read them all, or the oldest releases
  # would drop out of the test without a word once there are more
  all=""
  page=1
  while [ "$page" -le 50 ]; do
    json="$(curl -fsSL --retry 3 --retry-all-errors --retry-delay 5 "${auth[@]}" "https://api.github.com/repos/$repo/releases?per_page=100&page=$page")"
    got="$(grep -o '"tag_name": *"[^"]*"' <<<"$json" | sed 's/.*"\([^"]*\)"$/\1/' || true)"
    if [ -z "$got" ]; then break; fi
    all="$all$got"$'\n'
    page=$((page + 1))
  done
  while IFS= read -r t; do
    if [ -n "$t" ]; then tags+=("$t"); fi
  done < <(printf '%s' "$all" | sort -V)
fi
if [ ${#tags[@]} -eq 0 ]; then echo "no releases found" >&2; exit 2; fi

sha() { if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failed=0

for tag in "${tags[@]}"; do
  asset="kite_${tag}_${os}_${arch}${ext}"
  dir="$work/$tag"
  mkdir -p "$dir/home" "$dir/ws"
  old="$dir/kite-old$ext"
  base="https://github.com/$repo/releases/download/$tag"
  if ! curl -fsSL --retry 3 --retry-all-errors --retry-delay 5 -o "$old" "$base/$asset" || ! curl -fsSL --retry 3 --retry-all-errors --retry-delay 5 -o "$dir/checksums.txt" "$base/checksums.txt"; then
    echo "FAIL $tag: could not download $asset"; failed=1; continue
  fi
  want="$(grep " \*\{0,1\}$asset\$" "$dir/checksums.txt" | cut -d' ' -f1 || true)"
  if [ -z "$want" ] || [ "$want" != "$(sha "$old")" ]; then
    echo "FAIL $tag: $asset does not match checksums.txt"; failed=1; continue
  fi
  chmod +x "$old"
  export KITE_HOME="$dir/home"

  # what the old version leaves behind; a command it does not have yet is skipped
  "$old" keys create upgrade-key >/dev/null 2>&1 || true
  "$old" schedule add nightly --cron "0 3 * * *" --workspace "$dir/ws" --task "say hello" >/dev/null 2>&1 || true
  "$old" hook add ci --workspace "$dir/ws" --task "look at the build" >/dev/null 2>&1 || true
  had=""
  for what in keys:upgrade-key schedule:nightly hook:ci; do
    cmd="${what%%:*}" name="${what##*:}"
    if "$old" "$cmd" list 2>/dev/null | grep -q "$name"; then had="$had $what"; fi
  done
  if [ ! -f "$dir/home/kite.db" ]; then
    echo "FAIL $tag: the old version made no database"; failed=1; continue
  fi

  # the new version, twice: the second run finds the database already moved
  ok=1
  for round in 1 2; do
    for what in $had; do
      cmd="${what%%:*}" name="${what##*:}"
      if ! out="$("$new" "$cmd" list 2>&1)" || ! grep -q "$name" <<<"$out"; then
        echo "FAIL $tag: run $round, \`kite $cmd list\` lost $name:"; echo "$out" | head -5; ok=0
      fi
    done
    if ! out="$("$new" audit verify 2>&1)"; then
      echo "FAIL $tag: run $round, \`kite audit verify\`:"; echo "$out" | head -5; ok=0
    fi
  done
  # and the new version still writes to it
  if ! out="$("$new" keys create after-upgrade 2>&1)"; then
    echo "FAIL $tag: \`kite keys create\` after the upgrade:"; echo "$out" | head -5; ok=0
  fi
  if [ $ok = 1 ]; then echo "ok   $tag (kept:${had:- nothing})"; else failed=1; fi
done

exit $failed
