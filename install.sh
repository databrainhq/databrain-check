#!/bin/sh
# Installs databrain-check from GitHub Releases and checks its SHA-256 first.
# Usage: curl -fsSL https://raw.githubusercontent.com/koushik-databrain/databrain-check/main/install.sh | sh
# Options (environment): VERSION=v0.1.0  BINDIR=/usr/local/bin
set -eu

REPO="koushik-databrain/databrain-check"
VERSION="${VERSION:-latest}"
BINDIR="${BINDIR:-}"

say() { printf '%s\n' "$*" >&2; }
fail() { say "databrain-check install: $*"; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || fail "needs $1"; }

need uname; need tar
if command -v curl >/dev/null 2>&1; then
  get() { curl -fsSL "$1" -o "$2"; }
  get_url() { curl -fsSLI -o /dev/null -w '%{url_effective}' "$1"; }
elif command -v wget >/dev/null 2>&1; then
  get() { wget -qO "$2" "$1"; }
  get_url() { wget -q --max-redirect=5 -S --spider "$1" 2>&1 | awk '/^  Location: /{u=$2} END{print u}'; }
else
  fail "needs curl or wget"
fi

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "this script supports Linux and macOS; on Windows download the zip from https://github.com/$REPO/releases" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) fail "unsupported CPU $(uname -m)" ;;
esac

if [ "$VERSION" = latest ]; then
  VERSION=$(get_url "https://github.com/$REPO/releases/latest" | sed 's#.*/tag/##' | tr -d '\r')
  [ -n "$VERSION" ] || fail "could not find the latest release"
fi
num=${VERSION#v}
file="databrain-check_${num}_${os}_${arch}.tar.gz"
base="https://github.com/$REPO/releases/download/$VERSION"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
say "downloading $file"
get "$base/$file" "$tmp/$file" || fail "download failed: $base/$file"
get "$base/checksums.txt" "$tmp/checksums.txt" || fail "download failed: checksums.txt"

want=$(awk -v f="$file" '$2==f {print $1}' "$tmp/checksums.txt")
[ -n "$want" ] || fail "$file is not in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/$file" | awk '{print $1}')
else got=$(shasum -a 256 "$tmp/$file" | awk '{print $1}'); fi
[ "$want" = "$got" ] || fail "checksum does not match: the download is damaged or changed"
say "checksum ok"

tar -xzf "$tmp/$file" -C "$tmp" databrain-check

if [ -z "$BINDIR" ]; then
  if [ -w /usr/local/bin ]; then BINDIR=/usr/local/bin; else BINDIR="$HOME/.local/bin"; fi
fi
mkdir -p "$BINDIR"
install -m 0755 "$tmp/databrain-check" "$BINDIR/databrain-check" 2>/dev/null || {
  cp "$tmp/databrain-check" "$BINDIR/databrain-check" && chmod 0755 "$BINDIR/databrain-check"; }
say "installed $BINDIR/databrain-check ($VERSION)"
case ":$PATH:" in *":$BINDIR:"*) ;; *) say "add $BINDIR to your PATH to run it by name" ;; esac
