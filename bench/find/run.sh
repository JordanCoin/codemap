#!/usr/bin/env bash
# Score codemap find on a fixed set of questions, one repository at a time in
# four processes, and say how sure the numbers are.
#
#   bench/find/run.sh SET CLONES OUT [-try name=number,...]...
#
# SET is tuning, open or sealed. Change weights by what tuning says, check the
# change on open, and run sealed once, when nothing will change any more.
# CLONES keeps the checkouts between runs; OUT gets one file per setting.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
set_name=$1; mkdir -p "$2" "$3/by-repo"; clones=$(cd "$2" && pwd); out=$(cd "$3" && pwd); shift 3

repos=$(awk -F'\t' -v s="$set_name" '$1 == s {print $2}' "$here/repos.tsv")
[ -n "$repos" ] || { echo "no such set: $set_name" >&2; exit 2; }
(cd "$here/../.." && go build -o "$out/score" ./bench/find)

while IFS=$'\t' read -r group name repo commit; do
  if [ "$group" = "$set_name" ] && [ ! -d "$clones/$name" ]; then
    echo "fetching $repo" >&2
    git init -q "$clones/$name.part"
    git -C "$clones/$name.part" fetch -q --depth 1 "https://github.com/$repo" "$commit"
    git -C "$clones/$name.part" checkout -q FETCH_HEAD
    mv "$clones/$name.part" "$clones/$name"
  fi
done < "$here/repos.tsv"

printf '%s\n' $repos | xargs -P 4 -I{} "$out/score" -repo {} -out "$out/by-repo/{}.json" "$@" \
  "$here/questions/$set_name.json" "$clones"
python3 "$here/compare.py" --join "$out" $repos
