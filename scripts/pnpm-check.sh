#!/bin/sh
# Installs shared-tsserver with the pnpm in a folder, in a project and globally, and starts both.
set -eu
home=$1
expected=$("$2" version --json)
pnpm="$home/node_modules/.bin/pnpm"
bins="$home/global:$home/global/bin"
mkdir -p "$home/project" "$home/global/bin"
export HOME="$home" PNPM_HOME="$home/global" PATH="$bins:$PATH" CI=1
export npm_config_store_dir="$home/store" pnpm_config_store_dir="$home/store"
cd "$home/project"
echo '{"private":true}' > package.json
"$pnpm" add shared-tsserver
test -L node_modules/shared-tsserver
test "$(node_modules/.bin/shared-tsserver version --json)" = "$expected"
"$pnpm" add -g shared-tsserver
installed=$(PATH="$bins" command -v shared-tsserver)
test "$("$installed" version --json)" = "$expected"
