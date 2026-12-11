#!/bin/sh
# Install the kern CLI on Linux or macOS.
#
#   curl -fsSL https://raw.githubusercontent.com/Dvorinka/kern/master/install.sh | sh
#
# KERN_VERSION=v0.24.0  pin a release (default: latest)
# KERN_INSTALL_DIR=...  target directory (default: ~/.local/bin)
set -eu

repo="Dvorinka/kern"
dir="${KERN_INSTALL_DIR:-$HOME/.local/bin}"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "unsupported OS $(uname -s); on Windows use install.ps1" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

tag="${KERN_VERSION:-}"
if [ -z "$tag" ]; then
  # The /latest redirect names the tag without an API call or token.
  tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest")
  tag="${tag##*/}"
fi
base="https://github.com/$repo/releases/download/$tag"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"

# Prefer the CLI-only archive; releases before it ship the full bundle.
asset=""
for name in "kern-cli-$tag-$os-$arch.tar.gz" "kern-$tag-$os-$arch.tar.gz"; do
  if grep -q "  $name\$" "$tmp/SHA256SUMS"; then asset=$name; break; fi
done
[ -n "$asset" ] || { echo "release $tag has no archive for $os/$arch" >&2; exit 1; }

curl -fsSL -o "$tmp/$asset" "$base/$asset"
want=$(awk -v f="$asset" '$2 == f {print $1}' "$tmp/SHA256SUMS")
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$asset" | awk '{print $1}')
else
  got=$(shasum -a 256 "$tmp/$asset" | awk '{print $1}')
fi
[ "$got" = "$want" ] || { echo "checksum mismatch for $asset" >&2; exit 1; }

tar xzf "$tmp/$asset" -C "$tmp" ./kern 2>/dev/null || tar xzf "$tmp/$asset" -C "$tmp" kern
mkdir -p "$dir"
install -m 0755 "$tmp/kern" "$dir/kern"
echo "kern $tag installed to $dir/kern"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "add $dir to your PATH" ;;
esac
