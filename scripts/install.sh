#!/bin/sh
# Installs a karga CLI build (Linux or macOS) into $KARGA_BIN_DIR (default /usr/local/bin) after
# checking it against the build's checksums.txt.
#
#   KARGA_BIN_DIR       where to put the binary
#   KARGA_DOWNLOAD_URL  where the archives and checksums.txt are (required: file://<repo>/dist after
#                       `make dist`, or a URL serving that directory)
#
# karga needs karga-agent on the host it manages: https://github.com/hasankaradmir/karga-agent
set -eu

bin_dir=${KARGA_BIN_DIR:-/usr/local/bin}

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $os in linux|darwin) ;; *) echo "unsupported OS: $os" >&2; exit 1 ;; esac
arch=$(uname -m)
case $arch in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) echo "unsupported architecture: $arch" >&2; exit 1 ;; esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

url=${KARGA_DOWNLOAD_URL:?set KARGA_DOWNLOAD_URL to the directory make dist wrote (file://<repo>/dist)}
archive="karga_${os}_${arch}.tar.gz"

for f in "$archive" checksums.txt; do
  curl -fsSL -o "$tmp/$f" "$url/$f"
done
want=$(grep " $archive\$" "$tmp/checksums.txt" | cut -d' ' -f1)
if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1); else got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1); fi
[ -n "$want" ] && [ "$want" = "$got" ] || { echo "checksum mismatch for $archive" >&2; exit 1; }

tar -xzf "$tmp/$archive" -C "$tmp"
# Under a temporary name next to it, then renamed: nothing ever runs half a file. A directory
# only root may write gets a binary only root may write (0755), not the installing user's.
if [ -w "$bin_dir" ]; then
  install -m 0755 "$tmp/karga" "$bin_dir/.karga.new"
  mv -f "$bin_dir/.karga.new" "$bin_dir/karga"
else
  as_root() { if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi; }
  as_root install -o root -g root -m 0755 "$tmp/karga" "$bin_dir/.karga.new"
  as_root mv -f "$bin_dir/.karga.new" "$bin_dir/karga"
fi
echo "karga installed to $bin_dir/karga"
