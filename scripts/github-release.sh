#!/bin/sh
set -eu
tag=$1
assets=$2
if release=$(gh release view "$tag" --json isDraft,assets --jq '"\(.isDraft) \(.assets | length)"' 2>/dev/null); then
  draft=${release%% *}
  count=${release#* }
  case "$draft" in true|false) ;; *) exit 1 ;; esac
  case "$count" in ''|*[!0-9]*) exit 1 ;; esac

  tmp=$(mktemp -d)
  trap 'rm -rf -- "$tmp"' EXIT
  mkdir "$tmp/current"
  if [ "$count" -gt 0 ]; then
    gh release download "$tag" --dir "$tmp/current"
  fi
  if [ "$draft" = false ]; then
    diff -qr "$assets" "$tmp/current"
    exit
  fi

  for file in "$tmp/current"/* "$tmp/current"/.[!.]* "$tmp/current"/..?*; do
    [ -e "$file" ] || continue
    cmp "$assets/${file##*/}" "$file"
  done
  for file in "$assets"/*; do
    if [ ! -e "$tmp/current/${file##*/}" ]; then
      gh release upload "$tag" "$file"
    fi
  done

  mkdir "$tmp/final"
  gh release download "$tag" --dir "$tmp/final"
  diff -qr "$assets" "$tmp/final"
  gh release edit "$tag" --draft=false --latest --verify-tag
else
  gh release create "$tag" "$assets"/* --verify-tag --title "$tag" --generate-notes --latest
fi
