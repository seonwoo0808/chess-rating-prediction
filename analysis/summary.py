"""Inspect encoded games without decoding their moves."""
import argparse
from collections import Counter

import pyarrow.parquet as pq
import numpy as np

parser = argparse.ArgumentParser()
parser.add_argument("files", nargs="+")
parser.add_argument("--limit", type=int, default=10000, help="first N games per file, 0 for all")
args = parser.parse_args()
if args.limit < 0:
    parser.error("--limit must be non-negative")
for path in args.files:
    counts = Counter()
    rating_sum = n = 0
    with pq.ParquetFile(path) as source:
        for batch in source.iter_batches(batch_size=8192, columns=["white_elo", "black_elo", "game_type"]):
            if args.limit:
                batch = batch.slice(0, args.limit - n)
            n += len(batch)
            rating_sum += sum(int(batch.column(i).to_numpy().sum()) for i in (0, 1))
            types = np.asarray(batch.column(2).to_pylist(), dtype=int)
            counts.update(dict(zip(["Bullet", "Blitz", "Rapid", "Classical"], types.sum(axis=0).tolist())))
            if n == args.limit:
                break
        print(path, "rows:", source.metadata.num_rows, "sample:", n,
              "mean rating:", round(rating_sum / (2 * n), 2) if n else None, dict(counts))
