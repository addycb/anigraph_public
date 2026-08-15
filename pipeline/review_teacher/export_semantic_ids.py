"""Train a small RQ-VAE over exported anime embeddings and emit Semantic IDs.

Background
----------
Meta (Rajput et al., NeurIPS'23) and several RecSys'25 papers (SXM, generative
retrieval tracks) show that replacing opaque item IDs with short tuples of
residual-quantized codes gives tree-based rerankers a compact, generalizing
feature. We train a tiny RQ-VAE directly on the L2-normalized text embeddings
produced by `export.py`, then dump:

  <basename>.parquet   columns: anime_id (int64), code_0..code_{L-1} (int32)
  <basename>_manifest.json   L, codebook_size, commitment_beta, recon_mse, ...

Prefix-ngram features (code_0, code_0||code_1, ...) are emitted as additional
string columns `prefix_1..prefix_L` so XGBoost/LightGBM can use them as
categorical features without extra glue.

Usage:
  python -m pipeline.review_teacher.export_semantic_ids \\
      [--config ...] [--input anime_embeddings.npz] \\
      [--levels 3] [--codebook-size 1024] [--epochs 30]
"""

from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path

from .config import Config, load, resolve_output_dir


def _train_rqvae(
    emb,
    levels: int,
    codebook_size: int,
    epochs: int,
    batch_size: int,
    lr: float,
    beta: float,
    seed: int,
):
    import numpy as np
    import torch
    from torch import nn

    torch.manual_seed(seed)
    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    X = torch.as_tensor(emb, dtype=torch.float32, device=device)
    N, D = X.shape

    hidden = max(256, D // 2)
    latent = max(64, D // 4)

    encoder = nn.Sequential(
        nn.Linear(D, hidden), nn.GELU(),
        nn.Linear(hidden, latent),
    ).to(device)
    decoder = nn.Sequential(
        nn.Linear(latent, hidden), nn.GELU(),
        nn.Linear(hidden, D),
    ).to(device)

    # Initialize codebooks with random samples from encoder output so the
    # first residual step has sane scale.
    with torch.no_grad():
        z_init = encoder(X[torch.randint(0, N, (codebook_size * levels,), device=device)])
    codebooks = nn.ParameterList([
        nn.Parameter(z_init[i * codebook_size:(i + 1) * codebook_size].clone())
        for i in range(levels)
    ]).to(device)

    opt = torch.optim.Adam(
        list(encoder.parameters()) + list(decoder.parameters()) + list(codebooks.parameters()),
        lr=lr,
    )

    def quantize(z):
        codes = []
        residual = z
        z_q = torch.zeros_like(z)
        commit_loss = 0.0
        for l in range(levels):
            cb = codebooks[l]                              # [K, latent]
            d2 = (residual.pow(2).sum(1, keepdim=True)
                  - 2 * residual @ cb.T
                  + cb.pow(2).sum(1))
            idx = d2.argmin(dim=1)                         # [B]
            q = cb[idx]
            commit_loss = commit_loss + (residual.detach() - q).pow(2).mean() \
                                       + beta * (residual - q.detach()).pow(2).mean()
            z_q = z_q + q
            residual = residual - q
            codes.append(idx)
        # Straight-through on the sum.
        z_q = z + (z_q - z).detach()
        return z_q, torch.stack(codes, dim=1), commit_loss

    t0 = time.time()
    for ep in range(epochs):
        perm = torch.randperm(N, device=device)
        total = 0.0
        nb = 0
        for s in range(0, N, batch_size):
            idx = perm[s:s + batch_size]
            x = X[idx]
            z = encoder(x)
            z_q, _, commit = quantize(z)
            x_hat = decoder(z_q)
            recon = (x_hat - x).pow(2).mean()
            loss = recon + commit
            opt.zero_grad()
            loss.backward()
            opt.step()
            total += float(loss.detach())
            nb += 1
        print(f"[semid] epoch {ep+1}/{epochs} loss={total/max(1,nb):.4f}", flush=True)

    encoder.eval()
    with torch.no_grad():
        all_codes = []
        all_recon = []
        for s in range(0, N, batch_size):
            x = X[s:s + batch_size]
            z = encoder(x)
            z_q, codes, _ = quantize(z)
            x_hat = decoder(z_q)
            all_codes.append(codes.cpu().numpy())
            all_recon.append((x_hat - x).pow(2).mean(dim=1).cpu().numpy())
        codes_np = np.concatenate(all_codes, axis=0)
        recon_mse = float(np.concatenate(all_recon).mean())
    return codes_np, recon_mse, round(time.time() - t0, 2)


def run(
    cfg: Config,
    input_path: Path,
    levels: int,
    codebook_size: int,
    epochs: int,
    batch_size: int,
    lr: float,
    beta: float,
) -> dict:
    import numpy as np

    data = np.load(input_path)
    ids = data["ids"].astype(np.int64)
    emb = data["emb"].astype(np.float32)
    print(f"[semid] loaded {emb.shape[0]:,} × {emb.shape[1]} from {input_path}", flush=True)

    codes, recon_mse, elapsed = _train_rqvae(
        emb, levels, codebook_size, epochs, batch_size, lr, beta,
        seed=cfg.train.seed,
    )

    out_dir = input_path.parent
    base = out_dir / "anime_semantic_id"

    # Parquet: anime_id + code_* + prefix_* (prefix_k = "c0-c1-...-c{k-1}").
    parquet_path = None
    try:
        import pyarrow as pa
        import pyarrow.parquet as pq

        cols = {"anime_id": pa.array(ids, type=pa.int64())}
        for l in range(levels):
            cols[f"code_{l}"] = pa.array(codes[:, l].astype(np.int32), type=pa.int32())
        # prefix-ngrams as strings so they can be fed as categoricals.
        for l in range(1, levels + 1):
            prefix = ["-".join(str(int(c)) for c in codes[i, :l]) for i in range(codes.shape[0])]
            cols[f"prefix_{l}"] = pa.array(prefix, type=pa.string())
        parquet_path = str(base) + ".parquet"
        pq.write_table(pa.table(cols), parquet_path)
    except Exception as e:
        print(f"[semid] parquet skipped ({e})", flush=True)

    # Also dump a plain npz for pure-numpy consumers.
    np.savez(str(base) + ".npz", ids=ids, codes=codes.astype(np.int32))

    usage_per_level = []
    for l in range(levels):
        used = int(np.unique(codes[:, l]).size)
        usage_per_level.append(used)

    meta = {
        "source_npz": str(input_path.relative_to(out_dir.parent)),
        "n_items": int(emb.shape[0]),
        "emb_dim": int(emb.shape[1]),
        "levels": levels,
        "codebook_size": codebook_size,
        "commitment_beta": beta,
        "recon_mse": recon_mse,
        "codebook_usage": usage_per_level,
        "epochs": epochs,
        "elapsed_sec": elapsed,
    }
    with open(str(base) + "_manifest.json", "w") as f:
        json.dump(meta, f, indent=2)
    print(
        f"[semid] wrote {codes.shape[0]:,} × {levels} codes → {base}.[parquet|npz] "
        f"(recon_mse={recon_mse:.4f}, codebook_usage={usage_per_level})",
        flush=True,
    )
    return meta


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--config", default=None)
    ap.add_argument("--input", default=None, help="Path to anime_embeddings.npz")
    ap.add_argument("--levels", type=int, default=3)
    ap.add_argument("--codebook-size", type=int, default=1024)
    ap.add_argument("--epochs", type=int, default=30)
    ap.add_argument("--batch-size", type=int, default=1024)
    ap.add_argument("--lr", type=float, default=1e-3)
    ap.add_argument("--beta", type=float, default=0.5)
    args = ap.parse_args(argv)

    cfg = load(args.config)
    out_dir = resolve_output_dir(cfg)
    input_path = Path(args.input) if args.input else out_dir / (cfg.export.artifact_basename + ".npz")
    if not input_path.is_file():
        raise SystemExit(f"[semid] no embeddings at {input_path}; run export.py first")
    run(cfg, input_path, args.levels, args.codebook_size, args.epochs,
        args.batch_size, args.lr, args.beta)
    return 0


if __name__ == "__main__":
    sys.exit(main())
