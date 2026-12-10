#!/bin/sh
# Development build of the server and all agent binaries into dist/build/
# (no Docker needed; uses this machine's Go). Releases do not use these files:
# release.sh takes the agents from the image so they match /downloads/.
set -eu
cd "$(dirname "$0")"
VERSION="${VERSION:-$(date +%Y.%m.%d)-dev}"
LDFLAGS="-s -w -X main.version=${VERSION}"
export CGO_ENABLED=0
OUT=dist/build
# Start clean so no file from an older build is left next to the new ones.
rm -rf "$OUT"
mkdir -p "$OUT/downloads"

for t in linux/amd64 linux/arm64 darwin/arm64; do
	GOOS="${t%/*}" GOARCH="${t#*/}" go build -trimpath -ldflags "$LDFLAGS" \
		-o "$OUT/monitoring-server-${t%/*}-${t#*/}" ./cmd/server
done
# Same names as the Dockerfile's agents stage and the server's /downloads/.
for f in linux-amd64 linux-arm64 linux-armv7 darwin-arm64 darwin-amd64 windows-amd64.exe; do
	os="${f%%-*}"; arch="${f#*-}"; arch="${arch%.exe}"; arm=""
	if [ "$arch" = armv7 ]; then arch=arm; arm=7; fi
	GOOS="$os" GOARCH="$arch" GOARM="$arm" go build -trimpath -ldflags "$LDFLAGS" \
		-o "$OUT/downloads/monitoring-agent-$f" ./cmd/agent
done
ls -lh "$OUT" "$OUT/downloads"
