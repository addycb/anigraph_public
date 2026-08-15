"""Build/train feature-family ablations from an existing LTR LibSVM dataset.

This is intentionally non-destructive: it reads a complete LTR dataset such as
output_reviewnlp_10k/ and writes masked copies + models under a new output root.

The ablations zero feature families instead of dropping columns, so trained
models still accept the normal full feature vector in eval_reranker.py.

Example:
  python run_feature_ablation_table.py \
      --source-dir output_reviewnlp_10k \
      --output-root output_ablation_table/reviewnlp_10k \
      --train
"""

from __future__ import annotations

import argparse
import json
import math
import os
import subprocess
import sys
from pathlib import Path


GROUPS = {
    "direct_cf": ["foldin_cf_dot", "foldin_cf_rank_inv"],
    "ease": ["ease_agg_score"],
    "tags": ["tag_cosine", "tag_jaccard_top10", "user_tag_entropy"],
    "production_network": ["studio_overlap", "staff_weighted_overlap", "franchise_match"],
    "item_user_stats": [
        "log_interaction_count",
        "mean_score",
        "year_gap",
        "user_list_size_log",
        "user_mean_score",
        "user_score_std",
    ],
    "review_nlp": ["desc_cosine", "axis_cosine"],
    "desc": ["desc_cosine"],
    "axis": ["axis_cosine"],
}


DEFAULT_VARIANTS = [
    "full",
    "no_direct_cf",
    "no_ease",
    "no_tags",
    "no_production_network",
    "no_item_user_stats",
    "no_review_nlp",
    "no_desc",
    "no_axis",
]


def load_feature_names(source_dir: Path) -> list[str]:
    with (source_dir / "ltr_feature_names.json").open() as f:
        payload = json.load(f)
    return list(payload["features"])


def variant_zero_features(variant: str, feature_names: list[str]) -> set[int]:
    if variant == "full":
        return set()
    if not variant.startswith("no_"):
        raise ValueError(f"unknown variant {variant!r}; expected full or no_<group>")
    group = variant.removeprefix("no_")
    wanted = set(GROUPS[group])
    return {i + 1 for i, name in enumerate(feature_names) if name in wanted}


def mask_libsvm(src: Path, dst: Path, zero_features: set[int]) -> dict:
    rows = 0
    positives = 0
    groups: set[str] = set()
    with src.open() as fin, dst.open("w") as fout:
        for line in fin:
            line = line.rstrip("\n")
            if not line:
                continue
            parts = line.split()
            label = float(parts[0])
            if label > 0:
                positives += 1
            if len(parts) > 1 and parts[1].startswith("qid:"):
                groups.add(parts[1][4:])
            out = parts[:2]
            for token in parts[2:]:
                idx_s, value_s = token.split(":", 1)
                idx = int(idx_s)
                if idx in zero_features:
                    value = "0"
                else:
                    value = value_s
                    try:
                        if not math.isfinite(float(value)):
                            value = "0"
                    except ValueError:
                        value = "0"
                out.append(f"{idx}:{value}")
            fout.write(" ".join(out))
            fout.write("\n")
            rows += 1
    return {"rows": rows, "groups": len(groups), "positives": positives}


def read_meta(path: Path) -> dict | None:
    if not path.exists():
        return None
    with path.open() as f:
        return json.load(f)


def train_variant(args: argparse.Namespace, variant_dir: Path) -> None:
    cmd = [
        sys.executable,
        "train_reranker.py",
        "--train",
        str(variant_dir / "ltr_train.svm"),
        "--val",
        str(variant_dir / "ltr_val.svm"),
        "--output",
        str(variant_dir / "reranker.json"),
        "--meta",
        str(variant_dir / "reranker_meta.json"),
        "--num-rounds",
        str(args.num_rounds),
        "--early-stopping-rounds",
        str(args.early_stopping_rounds),
        "--max-depth",
        str(args.max_depth),
        "--eta",
        str(args.eta),
        "--subsample",
        str(args.subsample),
        "--colsample-bytree",
        str(args.colsample_bytree),
        "--min-child-weight",
        str(args.min_child_weight),
        "--lambda-reg",
        str(args.lambda_reg),
        "--seed",
        str(args.seed),
        "--nthread",
        str(args.nthread),
        "--device",
        args.device,
    ]
    subprocess.run(cmd, check=True)


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--source-dir", default="output_reviewnlp_10k")
    ap.add_argument("--output-root", default="output_ablation_table/reviewnlp_10k")
    ap.add_argument("--variants", nargs="*", default=DEFAULT_VARIANTS)
    ap.add_argument("--train", action="store_true", help="train each ablated dataset")
    ap.add_argument("--force", action="store_true", help="overwrite masked LibSVM files")
    ap.add_argument("--num-rounds", type=int, default=1000)
    ap.add_argument("--early-stopping-rounds", type=int, default=50)
    ap.add_argument("--max-depth", type=int, default=6)
    ap.add_argument("--eta", type=float, default=0.05)
    ap.add_argument("--subsample", type=float, default=0.8)
    ap.add_argument("--colsample-bytree", type=float, default=0.8)
    ap.add_argument("--min-child-weight", type=float, default=1.0)
    ap.add_argument("--lambda-reg", type=float, default=1.0)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--nthread", type=int, default=os.cpu_count() or 1)
    ap.add_argument("--device", default="cpu")
    args = ap.parse_args()

    source_dir = Path(args.source_dir)
    output_root = Path(args.output_root)
    feature_names = load_feature_names(source_dir)
    output_root.mkdir(parents=True, exist_ok=True)

    rows = []
    for variant in args.variants:
        variant_dir = output_root / variant
        variant_dir.mkdir(parents=True, exist_ok=True)
        zero_features = variant_zero_features(variant, feature_names)
        zero_names = [feature_names[i - 1] for i in sorted(zero_features)]

        names_path = variant_dir / "ltr_feature_names.json"
        with names_path.open("w") as f:
            json.dump({"features": feature_names, "zeroed_features": zero_names}, f, indent=2)

        stats = {}
        for split in ("train", "val"):
            src = source_dir / f"ltr_{split}.svm"
            dst = variant_dir / f"ltr_{split}.svm"
            if dst.exists() and not args.force:
                print(f"[skip] {dst} exists; pass --force to rebuild")
            else:
                print(f"[mask] {variant} {split}: zeroing {zero_names or 'nothing'}")
                stats[split] = mask_libsvm(src, dst, zero_features)

        if args.train:
            meta_path = variant_dir / "reranker_meta.json"
            if meta_path.exists() and not args.force:
                print(f"[skip] {meta_path} exists; pass --force to retrain")
            else:
                print(f"[train] {variant}")
                train_variant(args, variant_dir)

        meta = read_meta(variant_dir / "reranker_meta.json")
        row = {
            "variant": variant,
            "zeroed_features": zero_names,
            "train_rows": stats.get("train", {}).get("rows"),
            "val_rows": stats.get("val", {}).get("rows"),
        }
        if meta:
            row.update({
                "best_val_ndcg_at_20": meta.get("best_val_ndcg_at_20"),
                "best_val_ndcg_at_50": meta.get("best_val_ndcg_at_50"),
                "num_rounds_used": meta.get("num_rounds_used"),
                "elapsed_seconds": meta.get("elapsed_seconds"),
            })
        rows.append(row)

    summary_path = output_root / "ablation_summary.json"
    with summary_path.open("w") as f:
        json.dump({"source_dir": str(source_dir), "features": feature_names, "rows": rows}, f, indent=2)
    print(f"[done] wrote {summary_path}")
    print(json.dumps(rows, indent=2))


if __name__ == "__main__":
    main()
