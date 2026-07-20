#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
project_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
version=$(tr -d '[:space:]' < "$project_root/VERSION")

case $(uname -s) in
  Darwin) target_os=darwin ;;
  Linux) target_os=linux ;;
  *)
    echo "remote-connect: unsupported operating system: $(uname -s)" >&2
    exit 1
    ;;
esac

case $(uname -m) in
  x86_64|amd64) target_arch=amd64 ;;
  arm64|aarch64) target_arch=arm64 ;;
  *)
    echo "remote-connect: unsupported architecture: $(uname -m)" >&2
    exit 1
    ;;
esac

asset="remote-connect_v${version}_${target_os}_${target_arch}"
release_url="https://github.com/peter-olom/asiri-remote-connect/releases/download/v${version}"
temp_dir=$(mktemp -d)
trap 'rm -rf "$temp_dir"' EXIT HUP INT TERM

download() {
  source_url=$1
  destination=$2
  if command -v curl >/dev/null 2>&1; then
    curl --fail --location --silent --show-error "$source_url" --output "$destination"
  elif command -v wget >/dev/null 2>&1; then
    wget --quiet "$source_url" --output-document "$destination"
  else
    echo "remote-connect: curl or wget is required to install the binary" >&2
    exit 1
  fi
}

download "$release_url/$asset" "$temp_dir/$asset"
download "$release_url/SHA256SUMS" "$temp_dir/SHA256SUMS"

expected=$(awk -v file="$asset" '$2 == file { print $1 }' "$temp_dir/SHA256SUMS")
if [ -z "$expected" ]; then
  echo "remote-connect: release checksum is missing for $asset" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$temp_dir/$asset" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
  actual=$(shasum -a 256 "$temp_dir/$asset" | awk '{ print $1 }')
else
  echo "remote-connect: sha256sum or shasum is required to verify the binary" >&2
  exit 1
fi

if [ "$actual" != "$expected" ]; then
  echo "remote-connect: checksum verification failed for $asset" >&2
  exit 1
fi

mkdir -p "$project_root/bin"
cp "$temp_dir/$asset" "$project_root/bin/remote-connect"
chmod 755 "$project_root/bin/remote-connect"
echo "Installed Remote Connect $version at $project_root/bin/remote-connect"
