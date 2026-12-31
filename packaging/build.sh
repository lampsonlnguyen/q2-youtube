#!/bin/sh
# Builds the Q2's app and its release zip, dist/q2-youtube-vX.Y.Z.zip, to unzip at the card's root.
#   sh packaging/build.sh
# Needs Go 1.22 or later and python3. Nothing is downloaded: the app uses Go's own library alone.
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/.." && pwd)
cd "$ROOT"
VERSION=$(sed -n 's/^const version = "\([0-9A-Za-z.-]*\)"$/\1/p' cmd/q2-youtube/main.go)
[ -n "$VERSION" ] || { echo "build.sh: no version in cmd/q2-youtube/main.go" >&2; exit 1; }
R=dist/.youtube
rm -rf "$R" dist/q2-youtube-*.zip
mkdir -p "$R"
CGO_ENABLED=0 GOOS=linux GOARCH=mipsle GOMIPS=softfloat \
    go build -trimpath -ldflags='-s -w -buildid=' -o "$R/q2-youtube" ./cmd/q2-youtube
cp packaging/run packaging/q2app packaging/icon.png packaging/icon-40.png packaging/pane.png packaging/bar-128.png packaging/bar-opus.png "$R/"
cat NOTICE licenses/MIT-q2-ytmusic.txt LICENSE > "$R/LICENSES.txt"
python3 -I packaging/package.py "$R" "dist/q2-youtube-v$VERSION.zip"
