#!/usr/bin/env bash
# Clone every repository in repos.tsv at its pinned commit: fetch.sh <dir>
set -euo pipefail
list="$(cd "$(dirname "$0")" && pwd)/repos.tsv"
mkdir -p "$1" && cd "$1"
export GIT_LFS_SKIP_SMUDGE=1
while IFS=$'\t' read -r _ repo sha _; do
  dir="${repo/\//__}"
  [ -d "$dir/.git" ] && continue
  git init -q "$dir"
  git -C "$dir" remote add origin "https://github.com/$repo"
  branch="$(git -C "$dir" ls-remote --symref origin HEAD | awk '/^ref:/{sub("refs/heads/","",$2); print $2}')"
  git -C "$dir" fetch -q --depth 1 origin "$sha"
  git -C "$dir" checkout -q -B "$branch" FETCH_HEAD
  git -C "$dir" update-ref "refs/remotes/origin/$branch" "$sha"
  git -C "$dir" symbolic-ref refs/remotes/origin/HEAD "refs/remotes/origin/$branch"
  echo "$dir"
done < "$list"
