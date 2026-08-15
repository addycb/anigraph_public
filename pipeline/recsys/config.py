import os


def _env_int(name: str, default: int) -> int:
    value = os.getenv(name)
    return default if value is None else int(value)


def _env_float(name: str, default: float) -> float:
    value = os.getenv(name)
    return default if value is None else float(value)


def _env_bool(name: str, default: bool) -> bool:
    value = os.getenv(name)
    if value is None:
        return default
    return value.strip().lower() in {"1", "true", "yes", "on"}


POSTGRES = {
    "host": os.getenv("POSTGRES_HOST", "localhost"),
    "port": os.getenv("POSTGRES_PORT", "5432"),
    "dbname": os.getenv("POSTGRES_DB", "anigraph"),
    "user": os.getenv("POSTGRES_USER", "anigraph"),
    "password": os.getenv("POSTGRES_PASSWORD", "anigraph"),
}

# XSimGCL hyperparameters
EMBEDDING_DIM = _env_int("EMBEDDING_DIM", 256)
LEARNING_RATE = _env_float("LEARNING_RATE", 1e-3)
L2_REG = _env_float("L2_REG", 1e-4)
BATCH_SIZE = _env_int("BATCH_SIZE", 8192)
NEG_SAMPLE_CHUNK_SIZE = _env_int("NEG_SAMPLE_CHUNK_SIZE", 1_000_000)
USE_GPU_NEGATIVE_SAMPLER = _env_bool("USE_GPU_NEGATIVE_SAMPLER", True)
MAX_TRAIN_BATCHES = _env_int("MAX_TRAIN_BATCHES", 0)
GRAPH_PROPAGATION = os.getenv("GRAPH_PROPAGATION", "square").strip().lower()
STAGE_CPU_SAMPLER_EPOCH_ON_DEVICE = _env_bool("STAGE_CPU_SAMPLER_EPOCH_ON_DEVICE", True)
CACHE_NDCG_ON_DEVICE = _env_bool("CACHE_NDCG_ON_DEVICE", False)
USE_AMP_BF16 = _env_bool("USE_AMP_BF16", False)
NUM_EPOCHS = _env_int("NUM_EPOCHS", 1000)
PATIENCE = _env_int("PATIENCE", 15)
VALIDATE_EVERY = _env_int("VALIDATE_EVERY", 1)

# LightGCN backbone
N_GCN_LAYERS = _env_int("N_GCN_LAYERS", 3)

# XSimGCL contrastive learning
CL_RATE = _env_float("CL_RATE", 0.05)      # weight of contrastive loss
CL_TEMP = _env_float("CL_TEMP", 0.5)       # InfoNCE temperature
CL_EPS = _env_float("CL_EPS", 0.1)         # noise perturbation magnitude
CL_LAYER = _env_int("CL_LAYER", 1)         # XSimGCL l_star contrastive layer

# Validation
VALIDATION_RATIO = 0.10
NDCG_K = 20

# Clustering
NUM_CLUSTERS = _env_int("NUM_CLUSTERS", 65)
CLUSTER_PCA_DIM = _env_int("CLUSTER_PCA_DIM", 48)
CLUSTER_MAX_ITER = _env_int("CLUSTER_MAX_ITER", 200)
CLUSTER_RANDOM_STATE = _env_int("CLUSTER_RANDOM_STATE", 42)
CLUSTER_USE_BISECTING = _env_bool("CLUSTER_USE_BISECTING", False)
CLUSTER_TOP_K = 200  # within-cluster items to store as recommendations
BRIDGE_TOP_K = 30    # cross-cluster bridge items per cluster
BRIDGE_MAX_PER_SOURCE_CLUSTER = 2  # cap bridges from any single neighbor cluster to force diversity

# Filtering thresholds
MIN_USER_INTERACTIONS = 5
MIN_ITEM_INTERACTIONS = 3
# Cap user density to filter out cataloger/scraper accounts that rate ~all items.
# Such users pollute item embeddings during graph propagation (they connect to
# nearly every item) and break uniform negative sampling. Set to 0 to disable.
MAX_USER_DENSITY_RATIO = _env_float("MAX_USER_DENSITY_RATIO", 0.5)

# Output directory
OUTPUT_DIR = os.getenv("ULTRAGCN_OUTPUT_DIR", "output")
