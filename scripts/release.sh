#!/usr/bin/env bash
set -euo pipefail

fail() { echo "$*" >&2; exit 1; }
version=${VERSION:?provide VERSION}
number='(0|[1-9][0-9]*)'
[[ $version =~ ^v$number\.$number\.$number$ ]] || fail "Expected vX.Y.Z"
sdk=github.com/kelindar/enclave
head=$(git rev-parse HEAD)
branch=${GITHUB_REF_NAME:?missing branch}
git fetch origin --tags "$branch"
latest=$(git tag --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -1 || true)
[[ $(printf '%s\n' "$latest" "$version" | sort -V | tail -1) == "$version" ]] || fail "Already released $latest"

# Re-running the same dispatch can complete missing releases without moving tags.
if git show-ref --verify --quiet "refs/tags/$version"; then
    [[ $(git rev-parse "$version^{commit}") == "$head" ]] || fail "$version already exists on another commit"
else
    [[ $(git rev-parse FETCH_HEAD) == "$head" ]] || fail "Branch advanced before release"
fi

drivers=()
tags=()
published=
for file in driver/*/go.mod; do
    dir=${file%/go.mod}
    drivers+=("$dir")
    tag=$dir/$version
    tags+=("HEAD:refs/tags/$tag")
    if git show-ref --verify --quiet "refs/tags/$tag"; then
        commit=$(git rev-parse "$tag^{commit}")
        [[ $(git rev-parse "$commit^") == "$head" && ${published:-$commit} == "$commit" ]] || fail "Conflicting tag $tag"
        published=$commit
    fi
done

release() {
    local tag=$1 title=$2 latest=$3 module=$4
    if ! gh release view "$tag" >/dev/null 2>&1; then
        gh release create "$tag" --verify-tag --title "$title" --latest="$latest" \
            --notes "Install with \`go get $module@$version\`."
    fi
}

./scripts/test.sh
git push origin "HEAD:refs/tags/$version"
release "$version" "$version" true "$sdk"

# Resolve the new tag directly, bypassing workspace overrides and proxy lag.
export GOWORK=off GONOPROXY=$sdk
for dir in "${drivers[@]}"; do
    (
        cd "$dir"
        go mod edit -require="$sdk@$version"
        go mod tidy
        [[ $(go list -m "$sdk") == "$sdk $version" ]] || fail "$dir did not select $version"
        go test -mod=readonly ./...
        go vet ./...
    )
    git add "$dir/go.mod" "$dir/go.sum"
done

# The examples import all drivers, so their minimum SDK version moves too.
(cd examples && go mod tidy && go test -mod=readonly ./...)
git add examples/go.mod examples/go.sum

if [[ -z $published ]]; then
    git -c user.name='github-actions[bot]' -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
        commit -m "Require Enclave SDK $version in all drivers"
    git push --atomic origin "HEAD:refs/heads/$branch" "${tags[@]}"
else
    git diff --cached --exit-code "$published" || fail "Published driver tree differs"
fi

for dir in "${drivers[@]}"; do
    release "$dir/$version" "$version-${dir##*/}" false "$sdk/$dir"
done
