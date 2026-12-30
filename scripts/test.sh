#!/bin/sh
# Go's ./... skips nested modules.
set -eu
cd "$(dirname "$0")/.."
for module in . examples driver/*; do
    (cd "$module" && go test "$@" ./...)
done
