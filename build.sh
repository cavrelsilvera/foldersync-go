#!/bin/sh
# Build two standalone binaries into ./dist. Requires Go 1.26 or newer.
#   dist/foldersync.exe   Windows desktop app
#   dist/foldersync       Linux build
# The Windows program is signed by scripts/sign.sh when signing.env exists.
set -e
cd "$(dirname "$0")"
mkdir -p dist
export CGO_ENABLED=0
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H=windowsgui" -o dist/foldersync.exe .
sh scripts/sign.sh dist/foldersync.exe
GOOS=linux GOARCH=amd64 go build -trimpath -o dist/foldersync .
cp internal/notices/THIRD_PARTY_NOTICES.txt dist/THIRD_PARTY_NOTICES.txt
echo "Built dist/foldersync.exe and dist/foldersync."
