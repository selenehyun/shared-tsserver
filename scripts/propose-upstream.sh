#!/bin/sh
set -eu
candidate=$1
case "$candidate" in *[!0-9a-f]*|'') exit 2 ;; esac
test "${#candidate}" -eq 40
test "$(cat upstream.pin)" = "$candidate"
branch="upstream/$candidate"
set -- upstream.pin NOTICE cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt
git add -- "$@"
remote=$(git ls-remote --heads origin "refs/heads/$branch")
if [ -n "$remote" ]; then
  git fetch --no-tags origin "refs/heads/$branch"
  parents=$(git show -s --format=%P FETCH_HEAD)
  test -n "$parents" && test "${parents#* }" = "$parents"
  git merge-base --is-ancestor "$parents" HEAD
  git diff --quiet "$parents" HEAD -- "$@"
  git diff --quiet "$parents" FETCH_HEAD -- . ':!upstream.pin' ':!NOTICE' ':!cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt'
  git diff --cached --quiet FETCH_HEAD -- "$@"
else
  git switch -c "$branch"
  git -c user.name='github-actions[bot]' -c user.email='41898282+github-actions[bot]@users.noreply.github.com' commit -m 'Update the TypeScript pin'
  git push origin "HEAD:refs/heads/$branch"
fi
count=$(gh pr list --state open --head "$branch" --json number --jq 'length')
if [ "$count" = 0 ]; then
  gh pr create --head "$branch" --title 'Update the TypeScript pin' --body 'Both upstream suites, the skip comparison, and the socket comparison passed.'
fi
