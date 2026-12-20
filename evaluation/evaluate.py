"""Reopen the recorded validation split and evaluate final weights on CPU."""
import argparse
import json
from pathlib import Path

import torch
from train.data import build_datasets
from train.data.manifest import dataset_manifest
from train.models import build_model
from train.engine import run_epoch


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("run", type=Path, help="directory containing model.pt and run.json")
    parser.add_argument("--batch-size", type=int, default=32)
    args = parser.parse_args()
    info = json.loads((args.run / "run.json").read_text())
    data = info["data"]
    files = [item["path"] for item in data["files"]]
    config = data["config"]
    if dataset_manifest(files, **config) != data:
        parser.error("Input files or preprocessing code differ from the training run.")
    _, validation = build_datasets(
        files, batch_size=args.batch_size, max_games=config["max_games"],
        validation_size=config["validation_size"], decoder=config["decoder"],
    )
    if validation.game_count != info["validation_games"]:
        parser.error("Validation size differs from the training run.")
    model = build_model()
    model.load_state_dict(torch.load(args.run / "model.pt", map_location="cpu", weights_only=True))
    print("Validation games:", validation.game_count)
    print(run_epoch(model, validation, device=torch.device("cpu"), precision="float32"))


if __name__ == "__main__":
    main()
