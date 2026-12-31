#!/usr/bin/env bash
# Writes the notes for a release to <out>, or leaves no file when there are none.
#
# docs/RELEASE_NOTES.md counts only if it changed since the previous tag, so a
# release never publishes the notes of the one before it.

set -euo pipefail

tag="${1:?usage: release-notes.sh <tag> <out>}"
out="${2:?usage: release-notes.sh <tag> <out>}"
notes="docs/RELEASE_NOTES.md"
repo="https://github.com/JordanCoin/codemap"

rm -f "$out"
previous="$(git describe --tags --abbrev=0 HEAD^)"

if ! git cat-file -e "HEAD:$notes" 2>/dev/null; then
  echo "::warning::No $notes. This release gets the commit list."
elif git diff --quiet "$previous" HEAD -- "$notes"; then
  echo "::warning::$notes has not changed since $previous. This release gets the commit list."
else
  git show "HEAD:$notes" > "$out"
  printf '\n**Full changelog:** %s/compare/%s...%s\n' "$repo" "$previous" "$tag" >> "$out"
  echo "Using $notes, changed since $previous."
fi
