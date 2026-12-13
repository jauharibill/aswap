#!/bin/sh
# Build release archives for a tag: sh scripts/release.sh v0.4.0
# Output: dist/aswap_<version>_<os>_<arch>.tar.gz, dist/checksums.txt, the apt
# packages in dist/*.deb and the repository in dist/apt (signed with the
# "aswap apt" GPG key, or unsigned with ASWAP_APT_UNSIGNED=1).
set -eu
tag="${1:?usage: release.sh vX.Y.Z}"
ver="${tag#v}"
cd "$(dirname "$0")/.."
rm -rf dist && mkdir -p dist
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os="${target%/*}"; arch="${target#*/}"
  name="aswap_${ver}_${os}_${arch}"
  mkdir -p "dist/$name"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X main.version=$tag" \
    -o "dist/$name/aswap" ./cmd/aswap
  cp LICENSE README.md "dist/$name/"
  tar -C dist -czf "dist/$name.tar.gz" "$name"
  rm -rf "dist/$name"
done
( cd dist && shasum -a 256 *.tar.gz > checksums.txt && cat checksums.txt )
python3 scripts/deb.py "$tag"
if [ "${ASWAP_APT_UNSIGNED:-0}" = 1 ]; then
  python3 scripts/apt.py --unsigned
else
  python3 scripts/apt.py
fi
