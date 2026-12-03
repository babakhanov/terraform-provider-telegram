#!/usr/bin/env bash
# Install a released terraform-provider-telegram into Terraform's / OpenTofu's
# implicit local mirror, for use before (or without) a registry.
#
#   scripts/install.sh 0.1.0                # this machine's platform
#   scripts/install.sh 0.1.0 linux_amd64    # another platform (for `providers lock`)
#
# The zip is verified against the release's SHA256SUMS. Pin the result in
# .terraform.lock.hcl (terraform providers lock) so later downloads are held
# to the same hashes.
set -euo pipefail

version="${1:?usage: install.sh <version> [os_arch]}"
version="${version#v}"
platform="${2:-$(uname -s | tr '[:upper:]' '[:lower:]')_$(uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')}"
repo="babakhanov/terraform-provider-telegram"
name="terraform-provider-telegram_${version}_${platform}.zip"
base="https://github.com/${repo}/releases/download/v${version}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/$name" "$base/$name"
curl -fsSL -o "$tmp/SHA256SUMS" "$base/terraform-provider-telegram_${version}_SHA256SUMS"

want="$(awk -v n="$name" '$2 == n { print $1 }' "$tmp/SHA256SUMS")"
[ -n "$want" ] || { echo "install.sh: $name is not listed in the release's SHA256SUMS" >&2; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then got="$(sha256sum "$tmp/$name" | awk '{print $1}')"; else got="$(shasum -a 256 "$tmp/$name" | awk '{print $1}')"; fi
[ "$want" = "$got" ] || { echo "install.sh: checksum mismatch for $name" >&2; exit 1; }

# Both tools read ~/.terraform.d/plugins; the packed layout keeps the zip.
for host in registry.terraform.io registry.opentofu.org; do
  dir="${TF_PLUGIN_MIRROR:-$HOME/.terraform.d/plugins}/$host/babakhanov/telegram"
  mkdir -p "$dir"
  cp "$tmp/$name" "$dir/$name"
done
echo "terraform-provider-telegram $version ($platform) installed to ${TF_PLUGIN_MIRROR:-$HOME/.terraform.d/plugins}"
