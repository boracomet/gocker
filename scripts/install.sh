#!/bin/sh
# Installs Gocker on Linux, macOS and FreeBSD.
#
#   curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sh
#
# With sudo it becomes a system service on ports 80 and 443. Without, it runs only for you.
# While the repository is private: GITHUB_TOKEN=<token that can read it> sh install.sh
# Options: VERSION=v0.1.0   NO_SERVICE=1 (only copy the program)
set -eu

repo=boracomet/gocker
say() { printf '%s\n' "$*"; }
fail() { say "gocker: $*" >&2; exit 1; }

case "$(uname -s)" in
  Linux) os=linux ;; Darwin) os=darwin ;; FreeBSD) os=freebsd ;;
  *) fail "this system is not supported: $(uname -s)" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;;
  *) fail "this processor is not supported: $(uname -m)" ;;
esac
# A shell translated by Rosetta says x86_64 on an Apple chip.
[ "$os" = darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ] && arch=arm64

if command -v curl >/dev/null 2>&1; then
  get() { curl -fsSL --proto '=https' --retry 3 "$@"; }
elif command -v fetch >/dev/null 2>&1 && [ -z "${GITHUB_TOKEN:-}" ]; then
  get() { fetch -qo "$3" "$1"; }
else
  fail "please install curl first"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
file="gocker-$os-$arch"
version=${VERSION:-latest}

if [ -n "${GITHUB_TOKEN:-}" ]; then
  # The token goes through a file, so it does not show up in the list of running programs.
  ( umask 077; printf 'header = "Authorization: Bearer %s"\n' "$GITHUB_TOKEN" > "$tmp/auth" )
  api="https://api.github.com/repos/$repo/releases"
  if [ "$version" = latest ]; then api="$api/latest"; else api="$api/tags/$version"; fi
  get -K "$tmp/auth" "$api" -o "$tmp/release.json" || fail "cannot read the release list; does the token have access to $repo?"
  asset() {
    tr ',' '\n' < "$tmp/release.json" | awk -v name="$1" '
      /"url": *"[^"]*\/releases\/assets\// { u=$0; sub(/.*"url": *"/, "", u); sub(/".*/, "", u) }
      /"name": *"/ { n=$0; sub(/.*"name": *"/, "", n); sub(/".*/, "", n); if (n == name) { print u; exit } }'
  }
  for f in "$file" checksums.txt; do
    u=$(asset "$f"); [ -n "$u" ] || fail "$f is not part of this release"
    get -K "$tmp/auth" -H 'Accept: application/octet-stream' "$u" -o "$tmp/$f"
  done
else
  if [ "$version" = latest ]; then base="https://github.com/$repo/releases/latest/download"; else base="https://github.com/$repo/releases/download/$version"; fi
  for f in "$file" checksums.txt; do get "$base/$f" -o "$tmp/$f" || fail "download failed: $base/$f"; done
fi

want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/checksums.txt")
if command -v sha256sum >/dev/null 2>&1; then have=$(sha256sum "$tmp/$file" | cut -d' ' -f1)
elif command -v shasum >/dev/null 2>&1; then have=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1)
else have=$(sha256 -q "$tmp/$file"); fi
[ -n "$want" ] && [ "$want" = "$have" ] || fail "the download is damaged (checksum does not match), nothing was installed"

if [ "$(id -u)" = 0 ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
mkdir -p "$dir"
new="$dir/.gocker.new"
cp "$tmp/$file" "$new"
chmod 755 "$new"
mv -f "$new" "$dir/gocker" # replaced in one step, also while the old one runs
say "Installed $("$dir/gocker" version) in $dir"

[ -n "${NO_SERVICE:-}" ] && exit 0
if [ "$("$dir/gocker" service status 2>/dev/null || true)" = "not installed" ]; then
  "$dir/gocker" service install
else
  "$dir/gocker" service restart
  say "Updated and restarted."
fi
case ":$PATH:" in *":$dir:"*) ;; *) say "Add $dir to your PATH to use the gocker command." ;; esac
