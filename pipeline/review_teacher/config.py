"""Centralized config for the review-teacher pipeline.

Values come from a YAML file (configs/default.yaml) with env-var overrides
for Postgres creds (reusing the same variables the rest of the pipeline
uses: POSTGRES_HOST / PORT / DB / USER / PASSWORD).
"""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import yaml


REPO_ROOT = Path(__file__).resolve().parents[2]
MODULE_ROOT = Path(__file__).resolve().parent
DEFAULT_CONFIG = MODULE_ROOT / "configs" / "default.yaml"


def postgres_dsn() -> dict:
    return {
        "host": os.getenv("POSTGRES_HOST", "localhost"),
        "port": os.getenv("POSTGRES_PORT", "5432"),
        "dbname": os.getenv("POSTGRES_DB", "anigraph"),
        "user": os.getenv("POSTGRES_USER", "anigraph"),
        "password": os.getenv("POSTGRES_PASSWORD", "anigraph"),
    }


@dataclass
class DataConfig:
    output_dir: str = "pipeline/review_teacher/artifacts"
    min_reviews_per_anime: int = 1
    max_reviews_per_anime: int = 40
    max_chars_per_review: int = 1200
    max_total_review_chars: int = 6000
    include_metadata_header: bool = True
    include_tags_top_k: int = 15
    include_genres: bool = True
    include_studios: bool = True


@dataclass
class TrainConfig:
    model_name: str = "intfloat/e5-large-v2"
    pool: str = "mean"              # "mean" (E5, NV-Embed) | "cls" (bge, sbert)
    text_prefix: str = "passage: "  # E5 convention; "" for bge / NV-Embed
    max_seq_length: int = 384
    batch_size: int = 64
    grad_accum: int = 1
    learning_rate: float = 2.0e-5
    delta_learning_rate: float | None = 1.0e-2  # head=delta uses this; zero-init embedding table wants encoder-style LR 100–1000× too small
    weight_decay: float = 0.01
    num_epochs: int = 500
    warmup_ratio: float = 0.05
    temperature: float = 0.05
    use_lora: bool = False
    lora_r: int = 16
    lora_alpha: int = 32
    lora_dropout: float = 0.05
    head: str = "delta"             # "full" | "delta"
    delta_dim: int | None = None    # None → encoder hidden size
    delta_l2: float = 0.0
    supervision: str = "colist"     # "franchise" | "colist" | "unsupervised"
    positives_path: str | None = None
    num_random_negatives: int = 64
    seed: int = 42
    mixed_precision: str = "bf16"
    save_every_steps: int = 0
    log_every_steps: int = 25
    max_records: int | None = None  # smoke-test clamp; null = use full corpus
    eval_ratio: float = 0.05        # fraction of colist anchors held out for eval
    eval_every_steps: int = 200     # 0 disables mid-training eval; final eval always runs
    eval_k: tuple[int, ...] = (10, 50)
    early_stop_patience: int = 10   # eval windows without MRR improvement before stopping


@dataclass
class ExportConfig:
    batch_size: int = 128
    normalize: bool = True
    artifact_basename: str = "anime_embeddings"


@dataclass
class Config:
    data: DataConfig = field(default_factory=DataConfig)
    train: TrainConfig = field(default_factory=TrainConfig)
    export: ExportConfig = field(default_factory=ExportConfig)


def _merge(dst: Any, src: dict):
    for k, v in src.items():
        if hasattr(dst, k):
            cur = getattr(dst, k)
            if hasattr(cur, "__dataclass_fields__") and isinstance(v, dict):
                _merge(cur, v)
            else:
                setattr(dst, k, v)


def load(path: str | Path | None = None) -> Config:
    cfg = Config()
    p = Path(path) if path else DEFAULT_CONFIG
    if p.is_file():
        with open(p) as f:
            raw = yaml.safe_load(f) or {}
        _merge(cfg, raw)
    return cfg


def resolve_output_dir(cfg: Config) -> Path:
    p = Path(cfg.data.output_dir)
    if not p.is_absolute():
        p = REPO_ROOT / p
    p.mkdir(parents=True, exist_ok=True)
    return p
