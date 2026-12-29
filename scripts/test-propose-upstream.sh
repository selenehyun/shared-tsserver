#!/bin/sh
set -eu
project=$(cd "$(dirname "$0")/.." && pwd -P)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
export GH_TEST_CALLS="$tmp/calls" PATH="$tmp:$PATH"
cat > "$tmp/gh" <<'GH'
#!/bin/sh
case "$1 $2" in
  'pr list') echo "${GH_TEST_OPEN:-0}" ;;
  'pr create') echo create >> "$GH_TEST_CALLS"; exit "${GH_TEST_STATUS:-0}" ;;
  *) exit 2 ;;
esac
GH
chmod +x "$tmp/gh"
git init -q --bare "$tmp/remote"
git init -q -b main "$tmp/local"
cd "$tmp/local"
mkdir -p cmd/shared-tsserver
touch NOTICE cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt
printf '%040d\n' 0 > upstream.pin
git add .
git commit -qm base
git remote add origin "$tmp/remote"
candidate=0123456789012345678901234567890123456789
echo "$candidate" > upstream.pin
if GH_TEST_STATUS=1 sh "$project/scripts/propose-upstream.sh" "$candidate"; then exit 1; fi
git switch -q main
echo documentation > README.md
git add README.md
git commit -qm "Advance base outside proposal paths"
echo "$candidate" > upstream.pin
sh "$project/scripts/propose-upstream.sh" "$candidate"
GH_TEST_OPEN=1 sh "$project/scripts/propose-upstream.sh" "$candidate"
test "$(wc -l < "$GH_TEST_CALLS" | tr -d ' ')" = 2
echo 'unverified change' > NOTICE
if sh "$project/scripts/propose-upstream.sh" "$candidate"; then exit 1; fi
test "$(wc -l < "$GH_TEST_CALLS" | tr -d ' ')" = 2
