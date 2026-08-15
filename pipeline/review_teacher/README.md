# Review-Text Teacher

An offline experiment track that trains a sentence-encoder teacher over
per-anime text (reviews + metadata) and exports dense embeddings keyed by
`anime_id`. Outputs are designed to drop cleanly into Anigraph's existing
retrieval and LTR paths — they do **not** replace them.

This pipeline lives fully under `pipeline/review_teacher/` and touches no
production code. It reads the same Postgres the rest of `pipeline/` uses.

---

## Why this exists

The NLP signals the recsys pipeline uses today (`description_vector`,
`anime_axis_score`) are curated bag-of-terms — good at interpretability,
capped at what the curated vocabulary covers. This track learns a **dense**
per-anime text representation that:

- captures what reviewers actually say, not just vocabulary hits;
- is a drop-in candidate for a `desc_cosine`-style LTR feature
  (see `build_ltr_dataset_reviewnlp.py`) without re-curating the vocab;
- can act as a retrieval side-channel (nearest text-neighbor anime) to
  complement the CF embeddings produced by XSimGCL.

## Pipeline

```
 Postgres (anime, anime_genre, anime_tag, anime_studio, anime_review,
           anilist_user_media)
                  │
                  ▼
   build_dataset.py      → corpus.jsonl + corpus_manifest.json
                  │
                  ▼
   build_positives.py    → colist_positives.json          (supervision=colist)
                  │        user-list co-occurrence neighbors
                  │
                  ▼      ──────────────────────────────────────────────
                         v0 path:  just run export.py with an HF id —
                         per RecSys'25 (Attimonelli et al.), a generalist
                         text embedder zero-shot often beats fine-tuning
                         on franchise/weak positives. Ship this first.
                         ──────────────────────────────────────────────
                  │
                  ▼
      train.py           → artifacts/model/     (full head — HF AutoModel)
                  │        artifacts/model/delta.pt  (delta head — frozen base)
                  │        contrastive bi-encoder, mixed in-batch + random negs
                  │
                  ▼
     export.py           → anime_embeddings.parquet / .npz / _manifest.json
                  │        accepts: HF id | full-ft dir | delta dir
                  │
                  ▼
  export_semantic_ids.py → anime_semantic_id.parquet / .npz
                  │        RQ-VAE codes (L=3 × 1024) + prefix-ngram cols
                  │
                  ▼
      eval.py            (optional) franchise_recall@k, avg_neighbor_cos
```

## Data contract

`corpus.jsonl` — one JSON record per line:

```json
{"anime_id": 5093, "franchise_id": 42, "title": "…",
 "text": "Title: … Genres: … Tags: … <review aggregate>",
 "n_reviews": 12, "review_chars": 5821}
```

`anime_embeddings.parquet` columns:

| column       | type                 |
|--------------|----------------------|
| `anime_id`   | `int64`              |
| `embedding`  | `list<float32>[dim]` |

`anime_embeddings.npz` keys:

- `ids`: `int64[N]`
- `emb`: `float32[N, D]`

`anime_id` values match `anime.id` — the same surrogate key the rest of
the recsys stack uses, so joining is trivial.

## Install

Any ROCm-less laptop or CUDA box can run a smoke test:

```bash
pip install -r pipeline/review_teacher/requirements.txt
pip install torch                 # CPU / CUDA. For ROCm, see deploy/.
```

## 1 — Smoke test locally (CPU-friendly)

Dry the whole flow end-to-end on a 200-anime slice, without training —
use a pretrained generalist encoder for the export step. This is also
the recommended **v0 teacher**: Attimonelli et al. (RecSys'25) find that
generalist text embedders typically beat fine-tuned baselines zero-shot,
so ship this before training anything.

```bash
python -m pipeline.review_teacher.build_dataset --limit 200
python -m pipeline.review_teacher.export \
    --model intfloat/e5-large-v2
python -m pipeline.review_teacher.eval --k 10 --max-items 500
```

Swap in `BAAI/bge-base-en-v1.5` or `nvidia/NV-Embed-v2` to compare; set
`pool`/`text_prefix` in the YAML to match the encoder's convention
(bge: `cls` + `""`, E5: `mean` + `"passage: "`).

Expected outputs under `pipeline/review_teacher/artifacts/`:

```
corpus.jsonl                       ~200 lines
corpus_manifest.json
anime_embeddings.npz
anime_embeddings.parquet           (if pyarrow installed)
anime_embeddings_manifest.json
```

## 2 — Prepare the full dataset

```bash
python -m pipeline.review_teacher.build_dataset \
    --config pipeline/review_teacher/configs/default.yaml

# For supervision=colist (default), also build the co-list positive index
# from anilist_user_media. Needs Postgres access; outputs colist_positives.json
# under artifacts/. Safe to re-run; takes minutes on ~500k users.
python -m pipeline.review_teacher.build_positives \
    --config pipeline/review_teacher/configs/default.yaml
```

## 3 — Train on an MI300X droplet

**Provision.** Authenticate `doctl`, then:

```bash
# ssh key first: doctl compute ssh-key list  → copy the fingerprint
export DO_SSH_KEY_ID=xx:xx:xx:…

bash pipeline/review_teacher/deploy/create_droplet.sh
```

The droplet boots with cloud-init (`deploy/cloud-init.yaml`) which
installs system deps and kicks `setup_mi300x.sh` to build a ROCm venv.
Poll from local:

```bash
ssh root@$DROPLET_IP 'tail -f /var/log/review-teacher-bootstrap.log'
```

**Push the corpus** (the droplet usually can't reach your Postgres):

```bash
REMOTE=root@$DROPLET_IP \
  bash pipeline/review_teacher/deploy/sync_to_remote.sh
```

**Train + export on the box:**

```bash
ssh root@$DROPLET_IP '
  REPO_DIR=$HOME/anigraph VENV_DIR=$HOME/venvs/review_teacher \
    bash $HOME/anigraph/pipeline/review_teacher/deploy/run_remote.sh --skip-build
'
```

**Pull artifacts back:**

```bash
REMOTE=root@$DROPLET_IP \
  bash pipeline/review_teacher/deploy/sync_from_remote.sh
```

Alternative (no DO): the same flow runs inside the ROCm container built
from `deploy/Dockerfile.rocm` on any ROCm host.

## 4 — Export anime embeddings (local, if you trained elsewhere)

```bash
# From a full-finetune checkpoint or a delta checkpoint — export.py
# auto-detects the delta.pt file:
python -m pipeline.review_teacher.export \
    --config pipeline/review_teacher/configs/default.yaml \
    --model  pipeline/review_teacher/artifacts/model

# Or straight from a HuggingFace id (zero-shot v0 teacher):
python -m pipeline.review_teacher.export \
    --config pipeline/review_teacher/configs/default.yaml \
    --model  intfloat/e5-large-v2
```

### 4b — Semantic IDs (optional)

Train a small RQ-VAE over the exported embeddings and emit short code
tuples per anime (Meta RQ-VAE / RecSys'25 generative retrieval tracks).
Drop-in categorical features for XGBoost/LightGBM rerankers:

```bash
python -m pipeline.review_teacher.export_semantic_ids \
    --levels 3 --codebook-size 1024 --epochs 30
```

Produces `anime_semantic_id.parquet` with `code_0..code_{L-1}` int columns
and `prefix_1..prefix_L` string columns, plus an npz for numpy consumers.

## 5 — Inspect outputs

```bash
python -m pipeline.review_teacher.eval --k 10

python - <<'PY'
import numpy as np, json
d = np.load("pipeline/review_teacher/artifacts/anime_embeddings.npz")
print("ids:", d["ids"].shape, "emb:", d["emb"].shape, d["emb"].dtype)
print("manifest:", json.load(open("pipeline/review_teacher/artifacts/anime_embeddings_manifest.json")))
PY
```

## Later — Wiring into Anigraph

Two clean insertion points, neither of which requires touching the
XSimGCL path:

1. **LTR feature.** Add a `teacher_cosine` feature alongside `desc_cosine`
   in a copy of `build_ltr_dataset_reviewnlp.py`. Load the `.npz`, L2-norm
   the user fold-in from train-split items, dot against candidate rows.
2. **Retrieval side-channel.** Build a faiss/hnsw index over the exported
   rows and return text-nearest items as an extra candidate source merged
   with CF candidates before reranking.

Both are additive; the existing `output/` and `output_reviewnlp*/`
pipelines keep working unchanged.

## Key design decisions

- **Bi-encoder, not cross-encoder.** We need per-anime embeddings, not
  pairwise scores. Cross-encoders would force all retrieval through
  re-ranking.
- **Franchise-sibling positives.** We already store `franchise_id`;
  siblings are free, reasonably-clean positives (same IP, different
  entries). No human labelling, no LLM calls.
- **SimCSE fallback per-example.** When an anime has no franchise
  sibling we fall back to a dropout view of the item itself, so every
  anime contributes to training without special-casing sampling.
- **In-batch negatives.** Simplest form of contrastive learning; scales
  nicely with MI300X's memory.
- **HF `AutoModel` + mean pool.** Lets you swap backbones (bge-small,
  bge-base, e5, gte) by changing `model_name` in the YAML. No lock-in
  to sentence-transformers.
- **Two output formats.** Parquet for analytics / pandas, npz for the
  numpy-native consumers (LTR feature builders already do this).

## Risks / limitations

- **Leakage.** Review text is aggregated across *all* users, not
  per-user, so a user fold-in built from `user_anime_list` train items
  does not leak held-out reviews. This mirrors what
  `build_ltr_dataset_reviewnlp.py` already does.
- **Cold-start anime.** Anime with no reviews get a metadata-only text.
  Their embedding is valid but noisier; consider dropping them from the
  LTR feature when `n_reviews == 0`.
- **Franchise positives are noisy.** Sequels are good; franchise reboots
  can be stylistically unrelated. Temperature 0.05 and in-batch negatives
  tolerate this; sharpen later if eval degrades.
- **Tokenizer/length.** Review text is long; we truncate per-review +
  total-char caps in `DataConfig`. Raise `max_total_review_chars` if the
  encoder supports longer context (bge-small tops out at 512 tokens).
- **ROCm wheel drift.** The bootstrap pins the `rocm6.2` index; update
  when DO ships a newer ROCm base image.
- **Popularity bias inheritance.** Meehan & Pauwels (RecSys'25) show that
  content-based cold-start teachers trained against user interaction
  signals inherit the long-tail distribution of the training data — more
  reviews ⇒ systematically higher cosine. This affects both the
  `supervision=colist` path (explicitly) and, to a smaller degree, the
  zero-shot GTE path (via reviewer-volume effects in the corpus text).
  Apply the post-hoc correction in `popbias_correction.py` at ranking
  time:
  ```python
  from pipeline.review_teacher.popbias_correction import corrected_scores
  adjusted = corrected_scores(raw, popularity=train_counts, alpha=0.2)
  ```
  Tune alpha against held-out `user_anime_list` splits — the right value
  is the one that flattens the score–popularity Spearman correlation
  without tanking precision@k.

## Files

```
pipeline/review_teacher/
├── README.md
├── __init__.py
├── config.py               dataclass config + YAML loader
├── configs/default.yaml    defaults (override with --config)
├── db.py                   psycopg2 connect()
├── build_dataset.py        SQL → corpus.jsonl + manifest
├── build_positives.py      anilist_user_media → colist_positives.json
├── positives.py            colist/franchise pair sampler
├── train.py                contrastive bi-encoder (head=full | delta)
├── export.py               per-anime embeddings (HF id | full | delta)
├── export_semantic_ids.py  RQ-VAE Semantic IDs (codes + prefix ngrams)
├── popbias_correction.py   post-hoc log-popularity correction
├── eval.py                 franchise_recall@k sanity check
├── requirements.txt
└── deploy/
    ├── setup_mi300x.sh     remote venv + ROCm torch bootstrap
    ├── cloud-init.yaml     DO droplet user-data
    ├── create_droplet.sh   doctl wrapper
    ├── Dockerfile.rocm     optional container path
    ├── sync_to_remote.sh   code + corpus push
    ├── sync_from_remote.sh artifacts pull
    └── run_remote.sh       build → train → export → eval on the remote
```
