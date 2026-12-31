#!/usr/bin/env bash
# gomcdc instruments one module. Use the workspace's selected dependencies and
# a disposable source tree so calls from other modules contribute evidence.
set -euo pipefail
mkdir -p coverage
report="$PWD/coverage/mcdc.json"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
find . -type f \( -name "*.go" -o -path "*/testdata/*" \) -print0 |
    tar --null -T - -cf - | tar -C "$work" -xf -
modules=(go.mod cmd/*/go.mod driver/*/go.mod examples/go.mod)
{
    grep -E '^(module|go) ' go.mod
    echo 'require ('
    awk '$2 ~ /^v[0-9]/ {print $1}' "${modules[@]}" | sort -u |
        xargs go list -m -f '{{if not .Main}}{{.Path}} {{.Version}}{{end}}'
    echo ')'
} > "$work/go.mod"
sort -u go.sum cmd/*/go.sum driver/*/go.sum examples/go.sum > "$work/go.sum"
cd "$work"
GOWORK=off gomcdc test --coverage=mcdc-masking --strict --format=json --output "$report" "$@" ./...
