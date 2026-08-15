import os

POSTGRES = {
    "host": os.getenv("POSTGRES_HOST", "localhost"),
    "port": os.getenv("POSTGRES_PORT", "5432"),
    "dbname": os.getenv("POSTGRES_DB", "anigraph"),
    "user": os.getenv("POSTGRES_USER", "anigraph"),
    "password": os.getenv("POSTGRES_PASSWORD", "anigraph"),
}

OPENAI_API_KEY = os.environ["OPENAI_API_KEY"]
OPENAI_MODEL = os.getenv("OPENAI_MODEL", "gpt-5-mini")

# Gaussian TF-IDF parameters (from Whitman 2002, Section 3.5)
# The Gaussian weight peaks at doc_freq = e^MU anime.
# MU=6.0 -> peak at ~403 anime (good for corpus of ~5000 anime, ~8% sweet spot)
# MU=7.0 -> peak at ~1097 anime (use if corpus grows significantly)
# SIGMA controls width: 0.9 is narrow (strongly favors the peak), 1.5 is wider
GAUSSIAN_MU = 6.0
GAUSSIAN_SIGMA = 0.9

# Target term list size
TARGET_TERMS = 450
MIN_BUCKET_SIZE = 20

# Minimum number of anime a term must be salient for to be considered
MIN_ANIME_SALIENCE = 10

# Minimum reviews an anime must have to be included in corpus analysis
MIN_REVIEWS_PER_ANIME = 3

# Per-anime top-N term caps by type (Whitman 2002, Section 5.1).
# Limits noisy low-frequency terms from inflating the global candidate pool.
TOP_N_PER_ANIME = {
    "n1": 1000,
    "n2": 5000,
    "np": 5000,
    "adj": 50,
}

# Phase 4: Axis discovery parameters
WORDNET_CONFIDENCE = 1.0
LLM_CONFIDENCE = 0.8
LLM_AXIS_BATCH_SIZE = 80  # terms per LLM batch for axis proposal
LLM_AXIS_TEMPERATURE = 0.1

BUCKETS = [
    "mood",
    "tone",
    "style",
    "theme",
    "pacing",
    "narrative_structure",
    "evaluation",
    "comparison",
    "genre_marker",
]
