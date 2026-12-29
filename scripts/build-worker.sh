#!/bin/sh
set -eu
version=${1:?usage: scripts/build-worker.sh VERSION}
case "$version" in
  *[!a-zA-Z0-9._-]*|.|..) echo "Invalid version" >&2; exit 2 ;;
esac
out=dist/$version
mkdir -p "$out"
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false \
    -ldflags="-s -w -X main.workerVersion=$version" \
    -o "$out/enclave-eino-linux-$arch" ./cmd/enclave-eino
done
cd "$out"
shasum -a 256 enclave-eino-linux-amd64 enclave-eino-linux-arm64 > SHA256SUMS
shasum -a 256 -c SHA256SUMS
