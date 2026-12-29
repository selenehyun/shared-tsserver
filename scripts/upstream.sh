#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
project=$(pwd -P)
mkdir -p .tooling bin
export GOPATH="${GOPATH:-$project/.tooling/gopath}"
export GOCACHE="${GOCACHE:-$project/.tooling/gocache}"
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.27.0}"
pin=$(cat upstream.pin)
if [ "${1:-}" = update ]; then
  test "$#" -eq 2
  pin=$2
  shift 2
fi
case "$pin" in
  *[!0-9a-f]*|'') exit 2 ;;
esac
test "${#pin}" -eq 40
src=.tooling/upstream
if [ -L "$src" ] && [ "$(git -C "$src" rev-parse HEAD 2>/dev/null || true)" != "$pin" ]; then
  unlink "$src"
fi
if [ ! -e "$src/.git" ]; then
  git init "$src"
fi
if ! git -C "$src" cat-file -e "$pin^{commit}" 2>/dev/null; then
  git -C "$src" fetch --depth=1 https://github.com/microsoft/TypeScript.git "$pin"
fi
if [ "$(git -C "$src" rev-parse HEAD 2>/dev/null || true)" != "$pin" ]; then
  git -C "$src" -c advice.detachedHead=false checkout --detach "$pin"
fi
git -C "$src" diff --quiet "$pin" -- tsc ':!tsc/internal/testutil/lsptestutil/lspclient.go'
if [ "${1:-}" = prepare ]; then
  exit
fi
overlay=$(python3 scripts/resolver-overlay.py .tooling/resolver-overlay)
if [ "${1:-}" = build ]; then
  go build -overlay "$overlay" -o bin/shared-tsserver ./cmd/shared-tsserver
  exit
fi
(cd "$src/tsc" && go mod download)
candidate=$(mktemp "$project/.tooling/shared-tsserver.XXXXXX")
trap 'unlink "$candidate" 2>/dev/null || true' EXIT
go build -overlay "$overlay" -o "$candidate" ./cmd/shared-tsserver
go test -overlay "$overlay" ./cmd/shared-tsserver
TS_RESOLVER_OVERLAY="$overlay" python3 scripts/check-upstream.py "$@"
mv "$candidate" bin/shared-tsserver
printf '%s\n' "$pin" > upstream.pin
