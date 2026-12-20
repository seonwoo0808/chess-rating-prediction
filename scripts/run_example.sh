#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p outputs
out=$(mktemp -d "$PWD/outputs/demo.XXXXXXXX")
echo "Demo: $out"
export OMP_NUM_THREADS=${OMP_NUM_THREADS:-2}
zstd -q examples/sample.pgn -o "$out/sample.pgn.zst"
PREFETCH_MIB=0 ./scripts/encode.sh "$out/sample.pgn.zst" "$out/sample.parquet"
cd train
uv sync --locked
.venv/bin/python ../analysis/summary.py "$out/sample.parquet"
.venv/bin/python -m train "$out/sample.parquet" --device cpu --precision float32 \
    --decoder python --epochs 1 --batch-size 2 --validation-size 0.33 \
    --checkpoint-dir "$out/checkpoints" --output-dir "$out/run"
.venv/bin/python ../evaluation/evaluate.py "$out/run" --batch-size 2
