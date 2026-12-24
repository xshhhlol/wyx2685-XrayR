#!/bin/sh
# Compile the pinned core with the reviewed fixes, without touching GOMODCACHE.
set -eu
cd "$(dirname "$0")/.."
root=$(pwd -P)
command=$1
shift
# Go records replacement paths even with -trimpath. Use a stable, relative
# path for shipped binaries and separate scratch space for parallel tests.
if [ "$command" = build ]; then
    mkdir -p out
    work="./out/.compat-26.3.27-$(go env GOOS)-$(go env GOARCH)"
    mkdir "$work" || exit 1
else
    work=$(mktemp -d)
fi
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
module=github.com/xtls/xray-core
version=v1.260327.0
export GOWORK=off
[ "$(go list -m -f '{{.Version}}' "$module")" = "$version" ] || {
    echo "Unexpected Xray-core version. Rebase the compatibility patch first." >&2
    exit 1
}
go mod download "$module"
src=$(go list -m -f '{{.Dir}}' "$module")
test -f "$src/go.mod"
mkdir "$work/core"
cp -R "$src/." "$work/core/"
chmod -R u+w "$work/core"
(cd "$work/core" && GIT_DIR=.git git apply --no-index --whitespace=nowarn "$root/patches/xray-core-26.3.27.patch")
cp go.mod "$work/compat.mod"
cp go.sum "$work/compat.sum"
go mod edit -modfile="$work/compat.mod" -replace="$module=$work/core"
go "$command" -modfile="$work/compat.mod" -mod=readonly "$@"
