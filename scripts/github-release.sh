#!/bin/sh
set -eu
tag=$1
assets=$2
if gh release view "$tag" >/dev/null 2>&1; then
  # Keep immutable releases intact and accept only the same assets.
  tmp=$(mktemp -d)
  trap 'rm -rf -- "$tmp"' EXIT
  gh release download "$tag" --dir "$tmp"
  diff -qr "$assets" "$tmp"
else
  gh release create "$tag" "$assets"/* --verify-tag --title "$tag" --generate-notes --latest
fi
