#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 2 ]]; then echo "Usage: $0 INPUT.pgn.zst OUTPUT.parquet" >&2; exit 2; fi
root=$(cd "$(dirname "$0")/.." && pwd)
input=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
mkdir -p "$(dirname "$2")"
output=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
cd "$root/origin-data-to-parquet"
exec go run . -prefetch-mib "${PREFETCH_MIB:-64}" -workers "${WORKERS:-2}" -o "$output" "$input"
