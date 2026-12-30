#!/bin/sh
set -eu
assets=$(cd "$1" && pwd -P)
official=$2
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export npm_config_cache="$tmp/cache"
target=$(node -p 'process.platform + "-" + process.arch')
python3 scripts/npm-pack.py "$assets" "$tmp/packages"
for package in "$tmp"/packages/*; do
  npm pack "$package" --ignore-scripts --offline --pack-destination "$tmp" --silent
done
npm install --prefix "$tmp/install" --ignore-scripts --offline --no-audit --no-fund \
  "$tmp"/shared-tsserver-[0-9]*.tgz "$tmp"/shared-tsserver-"$target"-[0-9]*.tgz
launcher="$tmp/install/node_modules/.bin/shared-tsserver"
binary="$tmp/install/node_modules/shared-tsserver-$target/bin/shared-tsserver"
gzip -dc "$assets/shared-tsserver-$target.gz" | cmp - "$binary"
if [ "$(uname -s)" = Darwin ]; then
  codesign --verify --strict "$binary"
fi
test "$("$launcher" version --json)" = "$("$binary" version --json)"
if "$launcher" invalid-command >"$tmp/launcher-error" 2>&1; then exit 1; else forwarded=$?; fi
if "$binary" invalid-command >"$tmp/native-error" 2>&1; then exit 1; else native=$?; fi
test "$forwarded" -eq "$native"
cmp "$tmp/launcher-error" "$tmp/native-error"
python3 scripts/socket-check.py "$launcher" "$official" "$binary"

# pnpm links the native package from a store, laid out differently in these two versions.
for pnpm in 10.34.10 12.31.0; do
  npm install --prefix "$tmp/pnpm-$pnpm" --ignore-scripts --no-audit --no-fund --silent "pnpm@$pnpm"
  node scripts/npm-check-registry.cjs "$tmp" sh scripts/pnpm-check.sh "$tmp/pnpm-$pnpm" "$binary"
done
