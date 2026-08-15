"""Contrastive bi-encoder training for the review teacher.

Two training recipes (select via config `train.head`):

  full   — full fine-tune of the encoder. Our original path.

  delta  — **freeze** the encoder, learn a small per-item *delta* offset
           added to the encoder's normalized embedding. This is the recipe
           that (a) RecSys'25 Pembek et al. found best for content-based
           item init, and (b) Rakuten's CCE (Fukumoto et al.) used at
           e-commerce scale. Preserves zero-shot generalization; very cheap.

Loss is in-batch InfoNCE augmented with K **uniform-random negatives**
(`train.num_random_negatives`) — Fukumoto et al. (RecSys'25 Rakuten) show
mixed negatives beat pure in-batch.

Pooling and the optional E5-style `"passage: "` prefix are configurable
via `train.pool` / `train.text_prefix`.

Usage:
  python -m pipeline.review_teacher.train \\
      --config pipeline/review_teacher/configs/default.yaml \\
      [--corpus pipeline/review_teacher/artifacts/corpus.jsonl] \\
      [--output pipeline/review_teacher/artifacts/model]
"""

from __future__ import annotations

import argparse
import json
import math
import random
import sys
import time
from pathlib import Path

from .config import Config, load, resolve_output_dir
from .positives import PairSampler, load_corpus


def _select_device(cfg: Config):
    import torch

    if torch.cuda.is_available():
        return torch.device("cuda"), cfg.train.mixed_precision
    return torch.device("cpu"), "no"


def _autocast_dtype(precision: str):
    import torch

    return {
        "bf16": torch.bfloat16,
        "fp16": torch.float16,
        "no": torch.float32,
    }.get(precision, torch.float32)


def _pool(last_hidden, attention_mask, kind: str):
    import torch

    if kind == "cls":
        return last_hidden[:, 0]
    # mean pool (default — E5, NV-Embed family)
    mask = attention_mask.unsqueeze(-1).to(last_hidden.dtype)
    summed = (last_hidden * mask).sum(dim=1)
    counts = mask.sum(dim=1).clamp(min=1.0)
    return summed / counts


def _build_model(cfg: Config):
    from transformers import AutoModel, AutoTokenizer

    tok = AutoTokenizer.from_pretrained(cfg.train.model_name)
    model = AutoModel.from_pretrained(cfg.train.model_name)

    if cfg.train.use_lora:
        try:
            from peft import LoraConfig, get_peft_model, TaskType

            lcfg = LoraConfig(
                r=cfg.train.lora_r,
                lora_alpha=cfg.train.lora_alpha,
                lora_dropout=cfg.train.lora_dropout,
                bias="none",
                task_type=TaskType.FEATURE_EXTRACTION,
                target_modules=["query", "key", "value", "dense"],
            )
            model = get_peft_model(model, lcfg)
            model.print_trainable_parameters()
        except Exception as e:  # pragma: no cover - lora is optional
            print(f"[train] LoRA requested but unavailable ({e}); continuing full-ft", flush=True)

    return tok, model


def _encode_tokens(model, batch, pool_kind: str):
    """Encoder forward → L2-normalized pooled embedding. No delta applied."""
    import torch

    out = model(**batch, return_dict=True)
    emb = _pool(out.last_hidden_state, batch["attention_mask"], pool_kind)
    return torch.nn.functional.normalize(emb, dim=-1)


def _apply_delta(enc_emb, delta_table, row_idx):
    """Add a per-item delta then re-normalize. row_idx: long tensor [B]."""
    import torch

    d = delta_table(row_idx)
    return torch.nn.functional.normalize(enc_emb + d, dim=-1)


def _pretokenize(tok, records, max_len, text_prefix: str):
    """Tokenize every record once. Returns a list of dicts (lists, not tensors)."""
    out = []
    for r in records:
        text = (text_prefix + r["text"]) if text_prefix else r["text"]
        enc = tok(
            text,
            truncation=True,
            max_length=max_len,
            return_attention_mask=True,
        )
        out.append({"input_ids": enc["input_ids"], "attention_mask": enc["attention_mask"]})
    return out


def _collate(tok, tokenized, indices, device):
    feats = [tokenized[i] for i in indices]
    return tok.pad(feats, padding=True, return_tensors="pt").to(device)


def _info_nce_mixed(anchor, positive, extra_neg, temperature: float, delta_l2_reg=None, labels=None):
    """InfoNCE with in-batch + extra_neg random negatives.

    anchor, positive: [B, D]  (L2-normalized)
    extra_neg:        [K, D] or None

    labels are arange(B): positive for anchor i is positive[i]; all other
    positives[j!=i] and all extra_neg rows are negatives.
    """
    import torch

    if extra_neg is not None and extra_neg.shape[0] > 0:
        candidates = torch.cat([positive, extra_neg], dim=0)  # [B+K, D]
    else:
        candidates = positive

    logits = anchor @ candidates.T / temperature               # [B, B+K]
    if labels is None:
        labels = torch.arange(anchor.size(0), device=anchor.device)
    loss_a = torch.nn.functional.cross_entropy(logits, labels)

    # Symmetric: also score positives against anchors (+ extra negatives).
    # extra_neg contribute one-sided (don't act as anchors).
    logits_b = positive @ anchor.T / temperature               # [B, B]
    loss_b = torch.nn.functional.cross_entropy(logits_b, labels)

    loss = 0.5 * (loss_a + loss_b)
    if delta_l2_reg is not None:
        loss = loss + delta_l2_reg
    return loss


def _split_eval_pairs(sampler, ratio: float, seed: int) -> list[tuple[int, int]]:
    """Pop one neighbor per chosen anchor from the colist index and return
    (anchor_row, held_row) pairs. Anchors must have ≥2 neighbors so training
    still has signal on them after the pop. Mutates sampler.colist in place.
    """
    if ratio <= 0 or not getattr(sampler, "colist", None):
        return []
    rng = random.Random(seed + 1)
    eligible = [a for a, nbrs in sampler.colist.items() if len(nbrs) >= 2]
    rng.shuffle(eligible)
    n_eval = int(len(eligible) * ratio)
    pairs: list[tuple[int, int]] = []
    for a in eligible[:n_eval]:
        nbrs = sampler.colist[a]
        held = nbrs.pop(rng.randrange(len(nbrs)))
        pairs.append((a, held))
    return pairs


def _eval_retrieval(
    encoder_cache,
    delta_table,
    eval_pairs: list[tuple[int, int]],
    eval_k,
    device,
) -> dict:
    """Recall@K / MRR for held-out colist pairs against the full item catalog."""
    import torch

    if not eval_pairs:
        return {}
    with torch.no_grad():
        if delta_table is not None:
            full = encoder_cache + delta_table.weight
        else:
            full = encoder_cache
        full = torch.nn.functional.normalize(full, dim=-1)
        anchors = torch.tensor([a for a, _ in eval_pairs], dtype=torch.long, device=device)
        held = torch.tensor([h for _, h in eval_pairs], dtype=torch.long, device=device)
        a_vecs = full.index_select(0, anchors)
        scores = a_vecs @ full.T
        # Block the anchor itself from retrieval so rank=1 means top among *other* items.
        scores.scatter_(1, anchors.unsqueeze(1), float("-inf"))
        held_scores = scores.gather(1, held.unsqueeze(1)).squeeze(1)
        ranks = (scores > held_scores.unsqueeze(1)).sum(dim=1) + 1
        metrics = {
            "eval_pairs": len(eval_pairs),
            "mrr": round(float((1.0 / ranks.float()).mean()), 5),
            "median_rank": int(ranks.float().median().item()),
        }
        for k in eval_k:
            metrics[f"recall@{k}"] = round(float((ranks <= int(k)).float().mean()), 5)
        return metrics


def _save_delta_checkpoint(save_dir, tok, delta_table, records, base_model_name: str):
    """Persist the delta checkpoint expected by export.py."""
    import torch

    tok.save_pretrained(save_dir)
    torch.save(
        {
            "delta_weight": delta_table.weight.detach().cpu(),
            "anime_ids": [int(r["anime_id"]) for r in records],
        },
        save_dir / "delta.pt",
    )
    (save_dir / "base_model.txt").write_text(base_model_name)


def run(cfg: Config, corpus_path: Path, output_dir: Path, profile: bool = False) -> Path:
    import torch
    from torch.optim import AdamW
    from torch.optim.lr_scheduler import LambdaLR

    random.seed(cfg.train.seed)
    torch.manual_seed(cfg.train.seed)

    records = load_corpus(corpus_path)
    if not records:
        raise SystemExit(f"[train] corpus is empty: {corpus_path}")
    if cfg.train.max_records and len(records) > cfg.train.max_records:
        print(
            f"[train] clamping corpus to first {cfg.train.max_records:,} records "
            f"(of {len(records):,}) — smoke mode",
            flush=True,
        )
        records = records[: cfg.train.max_records]
    print(f"[train] {len(records):,} training records", flush=True)

    # Resolve colist path from config if needed.
    out_root = output_dir.parent
    colist_path = cfg.train.positives_path
    if cfg.train.supervision == "colist" and colist_path is None:
        colist_path = out_root / "colist_positives.json"

    sampler = PairSampler(
        records,
        supervision=cfg.train.supervision,
        seed=cfg.train.seed,
        colist_path=colist_path,
    )

    eval_pairs = _split_eval_pairs(sampler, cfg.train.eval_ratio, cfg.train.seed)
    if eval_pairs:
        print(
            f"[train] held out {len(eval_pairs):,} colist pairs for eval "
            f"(ratio={cfg.train.eval_ratio})",
            flush=True,
        )

    device, precision = _select_device(cfg)
    print(f"[train] device={device} precision={precision} head={cfg.train.head}", flush=True)

    tok, model = _build_model(cfg)
    model.to(device)

    print("[train] pre-tokenizing corpus…", flush=True)
    tokenized = _pretokenize(tok, records, cfg.train.max_seq_length, cfg.train.text_prefix)

    # Determine hidden size from a one-off forward. Cheap.
    with torch.no_grad():
        probe = _collate(tok, tokenized, [0], device)
        hidden = model(**probe, return_dict=True).last_hidden_state.shape[-1]
    delta_dim = cfg.train.delta_dim or hidden

    autocast_dtype = _autocast_dtype(cfg.train.mixed_precision)
    use_autocast = device.type == "cuda" and cfg.train.mixed_precision != "no"

    delta_table: "torch.nn.Embedding | None" = None
    encoder_cache: "torch.Tensor | None" = None
    if cfg.train.head == "delta":
        # Freeze encoder.
        for p in model.parameters():
            p.requires_grad = False
        model.eval()  # dropout off on the encoder path
        # Per-item delta, zero-init so training starts at the zero-shot embedding.
        delta_table = torch.nn.Embedding(len(records), delta_dim).to(device)
        torch.nn.init.zeros_(delta_table.weight)
        if delta_dim != hidden:
            raise SystemExit(
                f"[train] delta_dim ({delta_dim}) must match encoder hidden size "
                f"({hidden}) since we add the delta to the encoder output."
            )
        trainable = [delta_table.weight]
        print(
            f"[train] head=delta — encoder frozen; learning [{len(records)} x {delta_dim}] delta table",
            flush=True,
        )

        # Encoder is frozen + eval; pooled embeddings are a function of the tokens
        # alone. Precompute once so the training loop is a lookup + delta + loss.
        cache_bs = max(cfg.export.batch_size, cfg.train.batch_size)
        print(
            f"[train] precomputing encoder cache ({len(records):,} items, bs={cache_bs})…",
            flush=True,
        )
        encoder_cache = torch.empty((len(records), hidden), device=device, dtype=torch.float32)
        t_cache = time.time()
        with torch.no_grad():
            for s in range(0, len(records), cache_bs):
                idx = list(range(s, min(s + cache_bs, len(records))))
                batch = _collate(tok, tokenized, idx, device)
                if use_autocast:
                    with torch.autocast(device_type="cuda", dtype=autocast_dtype):
                        vec = _encode_tokens(model, batch, cfg.train.pool)
                else:
                    vec = _encode_tokens(model, batch, cfg.train.pool)
                encoder_cache[s : s + len(idx)] = vec.float()
        print(
            f"[train] encoder cache ready in {time.time() - t_cache:.1f}s "
            f"({encoder_cache.element_size() * encoder_cache.numel() / 1e6:.0f} MB)",
            flush=True,
        )
    else:
        model.train()
        # torch.compile the encoder for the full-ft path. Wrapped in try/except so
        # a compile failure falls back to eager instead of killing a long run.
        try:
            model = torch.compile(model)
            print("[train] torch.compile enabled for head=full", flush=True)
        except Exception as e:
            print(f"[train] torch.compile unavailable ({e}); running eager", flush=True)
        trainable = [p for p in model.parameters() if p.requires_grad]
        print(f"[train] head=full — full fine-tune", flush=True)

    steps_per_epoch = math.ceil(len(records) / cfg.train.batch_size)
    total_steps = steps_per_epoch * cfg.train.num_epochs
    warmup = max(1, int(total_steps * cfg.train.warmup_ratio))

    # Fused AdamW is a real win for the full-ft path (many params, many kernel
    # launches); negligible for delta (one small embedding table). Only request
    # it on CUDA-like devices where it's implemented.
    fused_ok = device.type == "cuda" and cfg.train.head == "full"
    if cfg.train.head == "delta":
        # Zero-init lookup table — encoder-scale LR + decay pins it at zero.
        delta_lr = cfg.train.delta_learning_rate or cfg.train.learning_rate
        opt_lr = delta_lr
        opt_wd = 0.0
        print(f"[train] delta optimizer: lr={delta_lr} weight_decay=0", flush=True)
    else:
        opt_lr = cfg.train.learning_rate
        opt_wd = cfg.train.weight_decay
    try:
        optim = AdamW(trainable, lr=opt_lr, weight_decay=opt_wd, fused=fused_ok or None)
    except (RuntimeError, TypeError):
        optim = AdamW(trainable, lr=opt_lr, weight_decay=opt_wd)

    def lr_lambda(step):
        if step < warmup:
            return step / max(1, warmup)
        prog = (step - warmup) / max(1, total_steps - warmup)
        return max(0.0, 1.0 - prog)

    sched = LambdaLR(optim, lr_lambda)

    scaler = torch.amp.GradScaler("cuda") if (use_autocast and precision == "fp16") else None

    output_dir.mkdir(parents=True, exist_ok=True)
    log_path = output_dir / "train_log.jsonl"
    logf = open(log_path, "w")

    N = len(records)
    K = max(0, int(cfg.train.num_random_negatives))
    label_cache: dict[int, "torch.Tensor"] = {}

    def _labels_for(batch_size: int):
        labels = label_cache.get(batch_size)
        if labels is None:
            labels = torch.arange(batch_size, device=device)
            label_cache[batch_size] = labels
        return labels

    def _encode_indices(idx_list_or_tensor):
        """Encode corpus indices → [len(indices), D]."""
        if cfg.train.head == "delta":
            # Cache hit: pooled+normalized encoder outputs were computed up-front
            # since the encoder is frozen + eval. Pull the rows, add the delta,
            # re-normalize. Zero transformer forwards in the training loop.
            if isinstance(idx_list_or_tensor, torch.Tensor):
                row_t = idx_list_or_tensor
            else:
                row_t = torch.as_tensor(idx_list_or_tensor, dtype=torch.long, device=device)
            enc = encoder_cache.index_select(0, row_t)
            return _apply_delta(enc, delta_table, row_t)
        batch = _collate(tok, tokenized, idx_list_or_tensor, device)
        return _encode_tokens(model, batch, cfg.train.pool)

    # --- optional torch.profiler: capture steps [prof_start, prof_end) ---
    prof = None
    prof_start, prof_end = 10, 20
    if profile:
        try:
            trace_path = output_dir / "torch_profile.json"
            summary_path = output_dir / "torch_profile_summary.txt"
            output_dir.mkdir(parents=True, exist_ok=True)
            activities = [torch.profiler.ProfilerActivity.CPU]
            if device.type == "cuda":
                activities.append(torch.profiler.ProfilerActivity.CUDA)

            def _on_trace(p):
                # Full chrome trace for ui.perfetto.dev / chrome://tracing
                p.export_chrome_trace(str(trace_path))
                # And a compact text summary that's actually pastable into chat.
                sort_key = "cuda_time_total" if device.type == "cuda" else "cpu_time_total"
                lines = [
                    f"# torch.profiler summary  (steps {prof_start}..{prof_end}, "
                    f"device={device.type}, sort={sort_key})",
                    "# top 20 ops by device time:",
                    p.key_averages().table(sort_by=sort_key, row_limit=20),
                    "",
                    "# top 20 ops by self-device time (leaf kernels):",
                    p.key_averages().table(
                        sort_by=f"self_{sort_key}", row_limit=20
                    ),
                ]
                summary_path.write_text("\n".join(lines))

            prof = torch.profiler.profile(
                activities=activities,
                schedule=torch.profiler.schedule(
                    wait=prof_start, warmup=2, active=prof_end - prof_start - 2, repeat=1
                ),
                on_trace_ready=_on_trace,
                record_shapes=False,
                with_stack=False,
            )
            prof.__enter__()
            print(
                f"[train] profiler on: capturing steps {prof_start}..{prof_end} → "
                f"{trace_path} + {summary_path}",
                flush=True,
            )
        except Exception as e:
            print(f"[train] profiler unavailable ({e}); continuing without", flush=True)
            prof = None

    best_eval: dict = {}
    best_metric = None
    best_delta_weight = None
    best_step = 0
    best_epoch = 0
    no_improve_evals = 0
    stop_training = False
    stopped_early = False
    stop_reason = ""

    if cfg.train.head == "delta" and eval_pairs:
        baseline = _eval_retrieval(
            encoder_cache, delta_table, eval_pairs, cfg.train.eval_k, device
        )
        baseline_log = {**baseline, "event": "eval_baseline", "step": 0}
        print(f"[train] baseline (zero-shot) eval {baseline_log}", flush=True)
        logf.write(json.dumps(baseline_log) + "\n")
        logf.flush()
        best_eval = baseline.copy()
        best_metric = float(baseline.get("mrr", 0.0))
        best_delta_weight = delta_table.weight.detach().cpu().clone()

    global_step = 0
    t0 = time.time()
    t_window = time.time()
    samples_window = 0
    for epoch in range(cfg.train.num_epochs):
        idx_a: list[int] = []
        idx_p: list[int] = []
        epoch_loss = 0.0
        epoch_batches = 0

        for i, j in sampler.epoch(shuffle=True):
            idx_a.append(i)
            idx_p.append(j)
            if len(idx_a) < cfg.train.batch_size:
                continue

            optim.zero_grad(set_to_none=True)

            # Sample K random negatives (avoid overlap with current batch).
            neg_idx: list[int] = []
            if K > 0:
                in_batch = set(idx_a) | set(idx_p)
                tries = 0
                while len(neg_idx) < K and tries < K * 4:
                    r = random.randrange(N)
                    if r not in in_batch:
                        neg_idx.append(r)
                    tries += 1

            a_idx_t = torch.as_tensor(idx_a, dtype=torch.long, device=device)
            p_idx_t = torch.as_tensor(idx_p, dtype=torch.long, device=device)
            neg_idx_t = (
                torch.as_tensor(neg_idx, dtype=torch.long, device=device)
                if neg_idx
                else None
            )
            labels = _labels_for(a_idx_t.numel())

            if use_autocast:
                with torch.autocast(device_type="cuda", dtype=autocast_dtype):
                    a = _encode_indices(a_idx_t)
                    p = _encode_indices(p_idx_t)
                    ng = _encode_indices(neg_idx_t) if neg_idx_t is not None else None
                    reg = None
                    if cfg.train.head == "delta" and cfg.train.delta_l2 > 0:
                        picked = torch.cat(
                            [a_idx_t, p_idx_t, neg_idx_t]
                            if neg_idx_t is not None
                            else [a_idx_t, p_idx_t]
                        )
                        reg = cfg.train.delta_l2 * (delta_table(picked) ** 2).mean()
                    loss = _info_nce_mixed(a, p, ng, cfg.train.temperature, reg, labels)
            else:
                a = _encode_indices(a_idx_t)
                p = _encode_indices(p_idx_t)
                ng = _encode_indices(neg_idx_t) if neg_idx_t is not None else None
                reg = None
                if cfg.train.head == "delta" and cfg.train.delta_l2 > 0:
                    picked = torch.cat(
                        [a_idx_t, p_idx_t, neg_idx_t]
                        if neg_idx_t is not None
                        else [a_idx_t, p_idx_t]
                    )
                    reg = cfg.train.delta_l2 * (delta_table(picked) ** 2).mean()
                loss = _info_nce_mixed(a, p, ng, cfg.train.temperature, reg, labels)

            if scaler is not None:
                scaler.scale(loss).backward()
                scaler.step(optim)
                scaler.update()
            else:
                loss.backward()
                optim.step()
            sched.step()

            lval = float(loss.detach().cpu())
            epoch_loss += lval
            epoch_batches += 1
            global_step += 1
            samples_window += cfg.train.batch_size

            if prof is not None:
                prof.step()
                if global_step >= prof_end:
                    try:
                        prof.__exit__(None, None, None)
                    except Exception:
                        pass
                    prof = None
                    print("[train] profiler trace written", flush=True)

            if global_step % cfg.train.log_every_steps == 0:
                now = time.time()
                dt = max(now - t_window, 1e-9)
                samples_per_sec = samples_window / dt
                steps_per_sec = cfg.train.log_every_steps / dt
                gpu_mem_mb = None
                if device.type == "cuda":
                    try:
                        gpu_mem_mb = round(torch.cuda.max_memory_allocated() / 1e6, 1)
                    except Exception:
                        gpu_mem_mb = None
                msg = {
                    "step": global_step,
                    "epoch": epoch,
                    "loss": round(lval, 5),
                    "lr": round(sched.get_last_lr()[0], 8),
                    "elapsed": round(now - t0, 1),
                    "samples_per_sec": round(samples_per_sec, 1),
                    "steps_per_sec": round(steps_per_sec, 2),
                    "gpu_mem_mb": gpu_mem_mb,
                }
                print(f"[train] {msg}", flush=True)
                logf.write(json.dumps(msg) + "\n")
                logf.flush()
                t_window = now
                samples_window = 0

            if (
                cfg.train.head == "delta"
                and eval_pairs
                and cfg.train.eval_every_steps > 0
                and global_step % cfg.train.eval_every_steps == 0
            ):
                metrics = _eval_retrieval(
                    encoder_cache, delta_table, eval_pairs, cfg.train.eval_k, device
                )
                metrics.update({"event": "eval", "step": global_step, "epoch": epoch})
                print(f"[train] eval {metrics}", flush=True)
                logf.write(json.dumps(metrics) + "\n")
                logf.flush()
                metric = float(metrics.get("mrr", 0.0))
                if best_metric is None or metric > best_metric:
                    best_metric = metric
                    best_eval = metrics.copy()
                    best_step = global_step
                    best_epoch = epoch
                    best_delta_weight = delta_table.weight.detach().cpu().clone()
                    no_improve_evals = 0
                else:
                    no_improve_evals += 1
                    if no_improve_evals >= cfg.train.early_stop_patience:
                        stopped_early = True
                        stop_training = True
                        stop_reason = (
                            f"no MRR improvement for {cfg.train.early_stop_patience} evals"
                        )
                        print(f"[train] early stop: {stop_reason}", flush=True)
                        break

            idx_a.clear()
            idx_p.clear()

        if epoch_batches:
            print(
                f"[train] epoch {epoch} mean loss={epoch_loss / epoch_batches:.4f}",
                flush=True,
            )
        if stop_training:
            break

    if prof is not None:
        try:
            prof.__exit__(None, None, None)
        except Exception:
            pass

    final_eval: dict = {}
    if cfg.train.head == "delta" and best_delta_weight is not None:
        delta_table.weight.data.copy_(best_delta_weight.to(device=device, dtype=delta_table.weight.dtype))

    if cfg.train.head == "delta" and eval_pairs:
        final_eval = _eval_retrieval(
            encoder_cache, delta_table, eval_pairs, cfg.train.eval_k, device
        )
        final_eval_log = {**final_eval, "event": "eval_final", "step": global_step}
        print(f"[train] final eval {final_eval_log}", flush=True)
        logf.write(json.dumps(final_eval_log) + "\n")
        logf.flush()

    # ------------------------------------------------------------------ save
    save_dir = output_dir
    if cfg.train.head == "full":
        if cfg.train.use_lora and hasattr(model, "merge_and_unload"):
            try:
                merged = model.merge_and_unload()
                merged.save_pretrained(save_dir)
            except Exception:
                model.save_pretrained(save_dir)
        else:
            model.save_pretrained(save_dir)
        tok.save_pretrained(save_dir)
    else:
        # delta: the encoder is untouched. Save only the delta table + a pointer
        # to the base model so export.py can reconstruct per-item embeddings.
        _save_delta_checkpoint(save_dir, tok, delta_table, records, cfg.train.model_name)

    meta = {
        "model_name": cfg.train.model_name,
        "head": cfg.train.head,
        "pool": cfg.train.pool,
        "text_prefix": cfg.train.text_prefix,
        "train_records": len(records),
        "epochs": cfg.train.num_epochs,
        "epochs_completed": epoch + 1,
        "batch_size": cfg.train.batch_size,
        "temperature": cfg.train.temperature,
        "supervision": cfg.train.supervision,
        "num_random_negatives": cfg.train.num_random_negatives,
        "use_lora": cfg.train.use_lora,
        "max_seq_length": cfg.train.max_seq_length,
        "elapsed_sec": round(time.time() - t0, 2),
        "learning_rate": cfg.train.learning_rate,
        "delta_learning_rate": cfg.train.delta_learning_rate,
        "delta_l2": cfg.train.delta_l2,
        "eval_ratio": cfg.train.eval_ratio,
        "eval_every_steps": cfg.train.eval_every_steps,
        "eval_k": list(cfg.train.eval_k),
        "early_stop_patience": cfg.train.early_stop_patience,
        "stopped_early": stopped_early,
        "stop_reason": stop_reason,
        "best_eval": best_eval,
        "best_step": best_step,
        "best_epoch": best_epoch,
        "final_eval": final_eval,
    }
    (save_dir / "train_meta.json").write_text(json.dumps(meta, indent=2))
    logf.close()

    print(f"[train] saved to {save_dir}", flush=True)
    return save_dir


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--config", default=None)
    ap.add_argument("--corpus", default=None)
    ap.add_argument("--output", default=None)
    ap.add_argument(
        "--profile",
        action="store_true",
        help="Capture a torch.profiler chrome trace for a short step window and exit cleanly.",
    )
    args = ap.parse_args(argv)

    cfg = load(args.config)
    out_root = resolve_output_dir(cfg)
    corpus_path = Path(args.corpus) if args.corpus else out_root / "corpus.jsonl"
    model_dir = Path(args.output) if args.output else out_root / "model"
    run(cfg, corpus_path, model_dir, profile=args.profile)
    return 0


if __name__ == "__main__":
    sys.exit(main())
