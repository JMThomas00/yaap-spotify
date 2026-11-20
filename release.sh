#!/usr/bin/env bash
# Builds the release zip for linux-amd64 (and linux-arm64) and, with "publish", makes the GitHub release.
#   ./release.sh            build into dist/
#   ./release.sh publish    build, then `gh release create v<version>` with the zips
set -euo pipefail
cd "$(dirname "$0")"
version=$(sed -n 's/^version = "\(.*\)"/\1/p' plugin.toml | head -1)
rm -rf dist && mkdir -p dist
for arch in amd64 arm64; do
  d=dist/yaap-spotify
  rm -rf "$d" && mkdir -p "$d"
  GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$d/yaap-spotify" .
  cp plugin.toml README.md "$d/"
  (cd dist && zip -qr "yaap-spotify-$version-linux-$arch.zip" yaap-spotify)
  rm -rf "$d"
done
(cd dist && sha256sum *.zip | tee SHA256SUMS)
if [ "${1:-}" = publish ]; then
  gh release create "v$version" dist/*.zip --title "v$version" --notes "Spotify player plugin for YAAP Radio, $version."
fi
