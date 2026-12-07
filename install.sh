#!/bin/sh
# Installs the sparkle command on macOS or Linux, after checking the download's SHA-256.
#
#   SPARKLE_VERSION      the version to install, such as 0.1.0; the latest by default
#   SPARKLE_INSTALL_DIR  where to put it; ~/.local/bin by default
#   SPARKLE_DOWNLOAD_URL a mirror of one release's files
set -eu

fail() {
  echo "$1" >&2
  exit 1
}

case $(uname -s) in
  Darwin) os=Darwin ;;
  Linux) os=Linux ;;
  *) fail "This script installs on macOS and Linux. For Windows, download the zip from https://github.com/sparklecomputer/sparkle-cli/releases" ;;
esac
case $(uname -m) in
  x86_64 | amd64) arch=x86_64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "There is no build for $(uname -m)." ;;
esac

releases=https://github.com/sparklecomputer/sparkle-cli/releases
if [ -n "${SPARKLE_DOWNLOAD_URL:-}" ]; then
  url=$SPARKLE_DOWNLOAD_URL
elif [ -n "${SPARKLE_VERSION:-}" ]; then
  url=$releases/download/v${SPARKLE_VERSION#v}
else
  url=$releases/latest/download
fi
dir=${SPARKLE_INSTALL_DIR:-$HOME/.local/bin}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
download() {
  curl --fail --silent --show-error --location --output "$tmp/$1" "$url/$1" || fail "Couldn't download $url/$1"
}

download checksums.txt
# The archives' names carry the version, which the latest release's address doesn't.
archive=$(awk -v suffix="_${os}_${arch}.tar.gz" 'index($2, suffix) { print $2; exit }' "$tmp/checksums.txt")
[ -n "$archive" ] || fail "The release at $url has no build for $os $arch."
download "$archive"

expected=$(awk -v file="$archive" '$2 == file { print $1 }' "$tmp/checksums.txt")
if command -v sha256sum >/dev/null; then
  actual=$(sha256sum "$tmp/$archive" | cut -d ' ' -f 1)
else
  actual=$(shasum -a 256 "$tmp/$archive" | cut -d ' ' -f 1)
fi
if [ "$actual" != "$expected" ]; then
  fail "The checksum of $archive doesn't match, so nothing was installed."
fi

tar -xzf "$tmp/$archive" -C "$tmp" sparkle
mkdir -p "$dir"
# Moved into place, because overwriting a running binary fails on Linux and breaks it on macOS.
cp "$tmp/sparkle" "$dir/.sparkle.new"
chmod 755 "$dir/.sparkle.new"
mv -f "$dir/.sparkle.new" "$dir/sparkle"

echo "Installed $("$dir/sparkle" --version) in $dir"
case ":$PATH:" in
  *":$dir:"*) echo "Next: sparkle login" ;;
  *) echo "Add $dir to your PATH, then run: sparkle login" ;;
esac
