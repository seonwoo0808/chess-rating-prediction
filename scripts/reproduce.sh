#!/usr/bin/env bash
# Replay the report's two training paths using the same epoch-1 checkpoint.
set -euo pipefail
cd "$(dirname "$0")/.."
months=(2024-09 2024-10 2024-12 2025-01 2025-02 2025-03 2025-04 2025-05 2025-06 2025-07 2025-08 2025-09 2025-11)
mode=${1:-}
case "$mode" in
  prepare)
    for month in "${months[@]}"; do
      raw="data/raw/lichess_db_standard_rated_$month.pgn.zst"
      parquet="data/parquet/$month.parquet"
      [[ -f "$parquet" ]] && continue
      [[ -f "$raw" ]] || ./download/month.sh "$month"
      ./scripts/encode.sh "$raw" "$parquet"
    done
    exit 0 ;;
  sample|full) ;;
  *) echo "Usage: $0 sample | prepare | full" >&2; exit 2 ;;
esac
mkdir -p outputs
out=$(mktemp -d "$PWD/outputs/replay.XXXXXXXX")
echo "Run directory: $out"
if [[ $mode == sample ]]; then
  export OMP_NUM_THREADS=${OMP_NUM_THREADS:-2}
  zstd -q examples/sample.pgn -o "$out/sample.pgn.zst"
  PREFETCH_MIB=0 ./scripts/encode.sh "$out/sample.pgn.zst" "$out/sample.parquet"
  files=("$out/sample.parquet")
  launch=(python -m train)
  opts=(--device cpu --precision float32 --batch-size 2 --validation-size 0.33 --decoder python)
else
  files=()
  for month in "${months[@]}"; do
    f="$PWD/data/parquet/$month.parquet"
    [[ -s $f ]] || { echo "Missing: $f" >&2; exit 1; }
    files+=("$f")
  done
  launch=(torchrun --standalone --nproc-per-node=3 -m train)
  opts=(--device cuda --precision bfloat16 --batch-size 1536 --validation-size 0.05 --decoder numba)
fi
# Keep the two versions isolated from the working tree and from one another.
git clone -q https://github.com/seonwoo0808/chess-rating-prediction-train.git "$out/source"
run_version() (
  name=$1
  ref=$2
  shift 2
  mkdir "$out/$name"
  git -C "$out/source" archive "$ref" | tar -x -C "$out/$name"
  cd "$out/$name"
  uv run --locked "${launch[@]}" "${files[@]}" "${opts[@]}" \
    --seed 42 --prefetch-batches 3 --shuffle-buffer 4096 --read-batch-size 512 \
    --learning-rate 0.0001 --checkpoint-dir "$out/$name/checkpoints" \
    --output-dir "$out/$name/run" "$@"
)
run_version baseline 0164f90e5b759de0fcce4e47347c5fead9829be7 --epochs 2
run_version step-lr acca61edb6ed44fe28a8065464e74d5e2d4713d7 --epochs 3 \
  --resume-from "$out/baseline/checkpoints/epoch-000001.pt" --lr-step-size 1 --lr-gamma 0.3
python3 - "$out" <<'PY'
import sys,json
from pathlib import Path
def read(name):
    return json.loads((Path(sys.argv[1])/name/'run/history.json').read_text())['val_origin_mae']
a,b=read('baseline'),read('step-lr')
if len(a)!=2 or len(b)!=3 or a[0]!=b[0]:
    raise SystemExit('Check history and the shared first epoch')
print('Validation MAE by epoch')
print('baseline:',a)
print('StepLR:  ',b)
print('Epoch 2 difference (baseline - StepLR):',a[1]-b[1])
PY
