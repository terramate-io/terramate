#!/bin/bash
# Copyright 2026 Terramate GmbH
# SPDX-License-Identifier: MPL-2.0

# Installs the Terragrunt versions that the Terragrunt extractor is verified
# against, for the conformance suite of the tg package.
#
# Usage: ./hack/install-terragrunt-versions.sh <directory>
#
# The binaries are installed as <directory>/terragrunt-<version>. Run the
# suite with TM_TEST_TERRAGRUNT_BINARIES set to the directory.

set -euo pipefail

if [ $# -ne 1 ]; then
    echo "usage: $0 <directory>" >&2
    exit 1
fi

dir="$1"
versions="$(dirname "$0")/../tg/testdata/conformance/terragrunt-versions.txt"

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$(uname -m)" in
    x86_64 | amd64) arch="amd64" ;;
    arm64 | aarch64) arch="arm64" ;;
    *)
        echo "unsupported architecture: $(uname -m)" >&2
        exit 1
        ;;
esac
asset="terragrunt_${os}_${arch}"

sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | cut -d ' ' -f 1
    else
        shasum -a 256 "$1" | cut -d ' ' -f 1
    fi
}

mkdir -p "$dir"

found=0
while read -r version name checksum; do
    if [ "$name" != "$asset" ]; then
        continue
    fi
    found=1

    target="$dir/terragrunt-$version"
    if [ -x "$target" ] && [ "$(sha256 "$target")" == "$checksum" ]; then
        echo "Terragrunt $version is installed"
        continue
    fi

    echo "Installing Terragrunt $version"
    curl --fail --silent --show-error --location --retry 3 \
        --output "$target.download" \
        "https://github.com/gruntwork-io/terragrunt/releases/download/v${version}/${asset}"

    actual="$(sha256 "$target.download")"
    if [ "$actual" != "$checksum" ]; then
        rm -f "$target.download"
        echo "checksum of Terragrunt $version ($asset) is $actual, want $checksum" >&2
        exit 1
    fi

    chmod +x "$target.download"
    mv "$target.download" "$target"
done < <(grep -v -e '^#' -e '^$' "$versions")

if [ "$found" -eq 0 ]; then
    echo "no Terragrunt version is listed for $asset in $versions" >&2
    exit 1
fi
