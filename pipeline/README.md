# Review NLP Pipeline

An Echo Nest–style "anime genome" built from the user-review corpus. Each anime ends up with a **descriptive vector** over a curated vocabulary plus a set of **bipolar axis scores** in `[-1, +1]`, both of which feed content-based recommendation signals.

References:
- Whitman, *Semantic Rank Reduction of Music Audio* (2002) — Gaussian-weighted TF-IDF, synant sets
- US Patent 2007/0240557 A1 — statistical term discovery
- US Patent 2008/0256042 A1 §0073 — description vector formulation

## Pipeline

```
  Postgres (anime_review)
          │
          ▼
  phase1_extract.py   spaCy POS + noun chunks → Gaussian-weighted TF-IDF
          │           (adjectives, unigrams, bigrams, noun phrases)
          ▼
       candidates.json
          │
          ▼
  phase2_curate.py    OpenAI filters/buckets terms:
          │           mood · tone · style · theme · pacing ·
          │           narrative_structure · evaluation · comparison · genre_marker
          ▼
       descriptive_term (Postgres)
          │
          ▼
  phase3_vectors.py   per-anime description vector
          │           v_i = (reviews containing term_i) / (total reviews)
          ▼
       description_vector (Postgres)
          │
          ▼
  phase4_axes.py      WordNet antonym/synonym expansion + LLM axis proposals →
                      bipolar axes; score each anime on each axis in [-1, +1]
          │
          ▼
       anime_axis_score (Postgres)
```

## Phases

### Phase 1 — Statistical term discovery (`phase1_extract.py`)

- Loads reviews in chunks from `anime_review`
- spaCy (`en_core_web_sm`, NER disabled) extracts adjectives, content unigrams, bigrams, and noun phrases
- Computes per-anime term frequencies and corpus-wide document frequencies
- Applies **Gaussian-weighted TF-IDF** for `n1` / `n2` / `np`:
  `s(t|M) = P(t|M) · exp(-(log f_d - μ)² / 2σ²)`
  with `μ = 6.0` (peak near ~403 anime) and `σ = 0.9`
- Uses **standard TF-IDF** for adjectives (POS filtering already removes noise; Whitman §5.4)
- Applies top-N caps per type per anime (`n1=1000`, `n2=5000`, `np=5000`, `adj=50`) to keep memory bounded
- Emits `candidates.json`

### Phase 2 — LLM curation (`phase2_curate.py`)

- Sends candidate terms to OpenAI in batches
- Removes character/show names, generic filler ("thing", "way"), plot-specific terms, and extraction artifacts
- Keeps genuinely descriptive terms and assigns each to one of 9 buckets
- Flags synonym clusters without merging them (Phase 4 handles pairing)
- Writes the curated vocabulary to `descriptive_term`

### Phase 3 — Description vectors (`phase3_vectors.py`)

- Per-anime vector: `v_i = (reviews containing term_i) / (total reviews)`
- Uses **simplemma** for dictionary-based lemmatization (~2MB RAM, no state accumulation) — avoids the spaCy `Vocab` growth that caused OOM on the full corpus
- Streams in chunks; writes vectors to `description_vector` per chunk so the full result never has to fit in memory

### Phase 4 — Bipolar axis discovery (`phase4_axes.py`)

- **WordNet pass**: NLTK antonym/synonym expansion over adjective terms (confidence `1.0`)
- **LLM pass**: OpenAI proposes axes for remaining unpaired terms (confidence `0.8`)
- Merge + dedupe, preferring WordNet; one axis per term
- Both poles must already exist in `descriptive_term`
- Scores each anime on each axis in `[-1, +1]` and writes to `anime_axis_score`

## Running

```bash
pip install -r requirements.txt
python -m spacy download en_core_web_sm

python phase1_extract.py --output candidates.json
python phase2_curate.py  --input candidates.json
python phase3_vectors.py
python phase4_axes.py
```

Environment:
- `POSTGRES_{HOST,PORT,DB,USER,PASSWORD}`
- `OPENAI_API_KEY`, `OPENAI_MODEL` (default `gpt-5-mini`)

Tunables live in `config.py` (Gaussian μ/σ, per-type top-N caps, bucket list, axis thresholds).

## Files

| File | Purpose |
|------|---------|
| `phase1_extract.py` | spaCy + Gaussian TF-IDF term discovery |
| `phase2_curate.py` | LLM term filtering & bucketing |
| `phase3_vectors.py` | Per-anime description vectors |
| `phase4_axes.py` | Bipolar axis discovery + scoring |
| `config.py` | Parameters (μ, σ, buckets, caps, confidences) |
| `db.py` | Postgres connection + upsert helpers |
| `filter_candidates.py` | Ad-hoc candidate filtering |
| `load_axes.py`, `load_curated.py` | Load precomputed outputs into Postgres |
| `axes.json`, `curated.csv`, `filtered.csv` | Checkpointed intermediate artifacts |
| `recsys/` | Collaborative-filtering training (XSimGCN and friends, separate from the NLP pipeline) |
