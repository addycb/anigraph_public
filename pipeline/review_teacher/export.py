"""Export per-anime embeddings from a trained (or pretrained) encoder.

Reads corpus.jsonl, loads a model, pools + L2-normalizes embeddings, and
writes three artifacts:

  <basename>.parquet    columns: anime_id (int64), embedding (fixed_size_list<float32>)
  <basename>.npz        ids: int64[N], emb: float32[N, D]
  <basename>_manifest.json   shapes, model id, training meta snapshot

Three input modes (--model):

  HuggingFace id (e.g. `intfloat/e5-large-v2`)
      Pure zero-shot export. Pool / text_prefix come from the config. This
      is the recommended v0 teacher (Attimonelli et al., RecSys'25:
      generalist text embedders often beat fine-tuned baselines zero-shot).

  Local model dir from a `head=full` training run
      Loaded with AutoModel.from_pretrained; behaves like a fine-tuned
      checkpoint. Pool / prefix again from config.

  Local model dir from a `head=delta` training run
      Contains `delta.pt` + `base_model.txt`. Encoder is the base HF model;
      per-anime delta is added before renormalization.

Usage:
  python -m pipeline.review_teacher.export \\
      --model intfloat/e5-large-v2     # or a local dir
      [--corpus ...] [--config ...]
"""

from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path

from .config import Config, load, resolve_output_dir
from .positives import load_corpus


def _pool(last_hidden, attention_mask, kind: str):
    if kind == "cls":
        return last_hidden[:, 0]
    mask = attention_mask.unsqueeze(-1).to(last_hidden.dtype)
    summed = (last_hidden * mask).sum(dim=1)
    counts = mask.sum(dim=1).clamp(min=1.0)
    return summed / counts


def _resolve_model_source(model_arg: str) -> tuple[str, Path | None]:
    """Return (base_model_id_or_path, delta_dir_or_None).

    If `model_arg` is a local dir and contains delta.pt, we load the base
    from `base_model.txt` and carry the delta separately.
    """
    p = Path(model_arg)
    if p.is_dir() and (p / "delta.pt").is_file():
        base = (p / "base_model.txt").read_text().strip()
        return base, p
    return model_arg, None


def run(cfg: Config, model_arg: str, corpus_path: Path, out_dir: Path) -> dict:
    import numpy as np
    import torch
    from transformers import AutoModel, AutoTokenizer

    records = load_corpus(corpus_path)
    if not records:
        raise SystemExit(f"[export] corpus is empty: {corpus_path}")

    base_model, delta_dir = _resolve_model_source(model_arg)

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(
        f"[export] device={device} base={base_model} "
        f"delta={'yes' if delta_dir else 'no'} n={len(records):,}",
        flush=True,
    )

    # Prefer tokenizer saved alongside the delta/full checkpoint if present.
    tok_src = str(delta_dir) if delta_dir else base_model
    if not Path(tok_src).is_dir() and delta_dir is None:
        tok_src = base_model
    try:
        tok = AutoTokenizer.from_pretrained(tok_src)
    except Exception:
        tok = AutoTokenizer.from_pretrained(base_model)
    model = AutoModel.from_pretrained(base_model).to(device)
    model.eval()

    delta_table = None
    anime_ids_from_ckpt: list[int] | None = None
    if delta_dir:
        blob = torch.load(delta_dir / "delta.pt", map_location=device)
        dw = blob["delta_weight"].to(device)
        delta_table = torch.nn.Embedding.from_pretrained(dw, freeze=True).to(device)
        anime_ids_from_ckpt = [int(x) for x in blob["anime_ids"]]

    ids = np.asarray([r["anime_id"] for r in records], dtype=np.int64)
    N = len(records)

    # If we have a delta table, verify that the corpus order matches the
    # training order — otherwise the index we use to look up the delta is wrong.
    delta_row_for = None
    if delta_table is not None and anime_ids_from_ckpt is not None:
        train_row = {aid: i for i, aid in enumerate(anime_ids_from_ckpt)}
        delta_row_for = np.asarray(
            [train_row.get(int(aid), -1) for aid in ids], dtype=np.int64
        )
        missing = int((delta_row_for < 0).sum())
        if missing:
            print(
                f"[export] warning: {missing} corpus items were not in the training "
                f"delta table; they will export as zero-shot (no delta added).",
                flush=True,
            )

    # Length-bucketed batching: sort by text length, restore at save.
    order = sorted(range(N), key=lambda i: len(records[i]["text"]))
    emb_sorted: "np.ndarray | None" = None
    dim: int | None = None

    bs = cfg.export.batch_size
    prefix = cfg.train.text_prefix or ""
    t0 = time.time()
    with torch.no_grad():
        for start in range(0, N, bs):
            sel = order[start : start + bs]
            texts = [prefix + records[i]["text"] for i in sel]
            enc = tok(
                texts,
                padding=True,
                truncation=True,
                max_length=cfg.train.max_seq_length,
                return_tensors="pt",
            ).to(device)
            out = model(**enc, return_dict=True)
            vec = _pool(out.last_hidden_state, enc["attention_mask"], cfg.train.pool)
            vec = torch.nn.functional.normalize(vec, dim=-1)
            if delta_table is not None and delta_row_for is not None:
                rows = torch.as_tensor(delta_row_for[sel], dtype=torch.long, device=device)
                valid = rows >= 0
                if valid.any():
                    d = torch.zeros_like(vec)
                    safe_rows = rows.clamp(min=0)
                    d_all = delta_table(safe_rows)
                    d[valid] = d_all[valid]
                    vec = torch.nn.functional.normalize(vec + d, dim=-1)
            elif cfg.export.normalize:
                # Already normalized above; no-op.
                pass
            vec_np = vec.float().cpu().numpy()
            if emb_sorted is None:
                dim = vec_np.shape[1]
                emb_sorted = np.empty((N, dim), dtype="float32")
            emb_sorted[start : start + len(sel)] = vec_np
            if (start // bs) % 20 == 0:
                done = start + len(sel)
                rate = done / max(1e-6, time.time() - t0)
                print(f"[export] {done}/{N} ({rate:.0f}/s)", flush=True)

    assert emb_sorted is not None
    emb = np.empty_like(emb_sorted)
    emb[np.asarray(order, dtype=np.int64)] = emb_sorted

    out_dir.mkdir(parents=True, exist_ok=True)
    base = out_dir / cfg.export.artifact_basename
    np.savez(str(base) + ".npz", ids=ids, emb=emb)

    parquet_path = None
    try:
        import pyarrow as pa
        import pyarrow.parquet as pq

        flat = pa.array(emb.reshape(-1), type=pa.float32())
        emb_col = pa.FixedSizeListArray.from_arrays(flat, list_size=int(emb.shape[1]))
        table = pa.table(
            {
                "anime_id": pa.array(ids, type=pa.int64()),
                "embedding": emb_col,
            }
        )
        parquet_path = str(base) + ".parquet"
        pq.write_table(table, parquet_path)
    except Exception as e:
        print(f"[export] parquet skipped ({e}); npz written", flush=True)

    meta = {
        "model": model_arg,
        "base_model": base_model,
        "delta_applied": delta_dir is not None,
        "pool": cfg.train.pool,
        "text_prefix": cfg.train.text_prefix,
        "n_items": int(emb.shape[0]),
        "dim": int(emb.shape[1]),
        "normalized": bool(cfg.export.normalize),
        "max_seq_length": cfg.train.max_seq_length,
        "npz_path": str(Path(str(base) + ".npz").relative_to(out_dir.parent)),
        "parquet_path": (
            str(Path(parquet_path).relative_to(out_dir.parent)) if parquet_path else None
        ),
        "elapsed_sec": round(time.time() - t0, 2),
    }
    if delta_dir:
        tmeta = delta_dir / "train_meta.json"
        if tmeta.is_file():
            try:
                meta["train_meta"] = json.loads(tmeta.read_text())
            except Exception:
                pass

    manifest_path = str(base) + "_manifest.json"
    with open(manifest_path, "w") as f:
        json.dump(meta, f, indent=2)

    print(f"[export] wrote {emb.shape[0]:,} × {emb.shape[1]} → {base}.[npz|parquet]", flush=True)
    return meta


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--config", default=None)
    ap.add_argument(
        "--model",
        required=True,
        help="HF model id (zero-shot), OR a local dir from train.py.",
    )
    ap.add_argument("--corpus", default=None)
    args = ap.parse_args(argv)

    cfg = load(args.config)
    out_dir = resolve_output_dir(cfg)
    corpus_path = Path(args.corpus) if args.corpus else out_dir / "corpus.jsonl"
    run(cfg, args.model, corpus_path, out_dir)
    return 0


if __name__ == "__main__":
    sys.exit(main())
