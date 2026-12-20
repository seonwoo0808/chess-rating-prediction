#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if ! compgen -G 'data/parquet/*.parquet' >/dev/null; then
    echo "No data/parquet/*.parquet files. Run scripts/encode.sh first." >&2
    exit 2
fi
mkdir -p outputs
out=$(mktemp -d "$PWD/outputs/train.XXXXXXXX")
echo "Training: $out"
cd train
uv sync --locked
exec .venv/bin/python -m train ../data/parquet --checkpoint-dir "$out/checkpoints" \
    --output-dir "$out/run" "$@"
