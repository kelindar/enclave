#!/usr/bin/env bash
# Count each statement once even when several test binaries import its package.
set -euo pipefail
mkdir -p coverage
packages=(./...)
for module in cmd/* driver/* examples; do
    packages+=("./$module/...")
done
go test -race -count=1 -covermode=atomic -coverpkg=github.com/kelindar/enclave/... \
    -coverprofile=coverage/raw "${packages[@]}"
awk '
    NR > 1 { blocks[$1] = $2; hits[$1] += $3 }
    END {
        print "mode: atomic"
        for (block in blocks) print block, blocks[block], hits[block]
    }
' coverage/raw > coverage/go
awk '
    NR > 1 { total += $2; if ($3 > 0) covered += $2 }
    END {
        if (!total) exit 1
        printf "Covered %d of %d statements (%.3f%%)\n", covered, total, 100 * covered / total
        exit (100 * covered < 95 * total)
    }
' coverage/go
