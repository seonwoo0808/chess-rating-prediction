#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 1 || ! $1 =~ ^[0-9]{4}-(0[1-9]|1[0-2])$ ]]; then
    echo "Usage: $0 YYYY-MM" >&2
    exit 2
fi
cd "$(dirname "$0")/.."
mkdir -p data/raw
file="lichess_db_standard_rated_$1.pgn.zst"
target="data/raw/$file"
if [[ -e $target ]]; then echo "Already exists: $target" >&2; exit 1; fi
curl --fail --location --retry 3 --continue-at - --output "$target.part" \
    "https://database.lichess.org/standard/$file"
zstd --test "$target.part"
mv "$target.part" "$target"
echo "$target"
