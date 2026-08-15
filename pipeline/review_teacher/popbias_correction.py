"""Post-hoc popularity-bias correction for content-based recommenders.

Meehan & Pauwels (RecSys'25, "Popularity bias inheritance in content-based
cold-start models") show that text-embedding teachers inherit the long-tail
distribution of their training data: frequently-reviewed anime get systematically
higher scores regardless of semantic match. The paper's recommended post-hoc
correction is a log-popularity re-weighting applied at scoring time:

    corrected_score(i) = raw_score(i) − alpha * log(1 + pop(i))

where `pop(i)` is the item's training-set interaction count and `alpha` is a
tunable strength. `alpha=0` disables correction; a typical value is 0.1–0.3.
The right alpha is the one that flattens the popularity–rank correlation on
a held-out slice without tanking precision@k; tune on the same eval split
used for ranking metrics.

This module is passive data — no import of the teacher or of the recsys
pipeline. Call `corrected_scores(scores, popularity, alpha)` from whatever
reranking / LTR code wants bias-adjusted outputs.

Usage (Python):
  from pipeline.review_teacher.popbias_correction import corrected_scores
  y = corrected_scores(raw, popularity, alpha=0.2)

Usage (CLI, reports the popularity-vs-score correlation before/after):
  python -m pipeline.review_teacher.popbias_correction \\
      --scores scores.npy --popularity pop.npy --alpha 0.2
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path


def corrected_scores(scores, popularity, alpha: float = 0.2):
    """Return scores with a log-popularity penalty subtracted.

    `scores` and `popularity` are array-likes of matching length. `popularity`
    is interaction counts in the training set (non-negative integers). alpha=0
    is a no-op; larger values penalize popular items more aggressively.
    """
    import numpy as np

    s = np.asarray(scores, dtype=np.float32)
    p = np.asarray(popularity, dtype=np.float32)
    if s.shape != p.shape:
        raise ValueError(f"shape mismatch: scores {s.shape} vs popularity {p.shape}")
    return s - float(alpha) * np.log1p(np.maximum(p, 0.0))


def popularity_score_correlation(scores, popularity) -> float:
    """Spearman rank correlation between scores and popularity. Range [-1, 1].

    A well-corrected model should push this near 0 on a held-out slice.
    """
    import numpy as np

    s = np.asarray(scores, dtype=np.float64)
    p = np.asarray(popularity, dtype=np.float64)
    if s.size < 2:
        return 0.0
    sr = s.argsort().argsort().astype(np.float64)
    pr = p.argsort().argsort().astype(np.float64)
    sr -= sr.mean(); pr -= pr.mean()
    denom = float(np.sqrt((sr * sr).sum() * (pr * pr).sum()))
    if denom == 0.0:
        return 0.0
    return float((sr * pr).sum() / denom)


def main(argv: list[str] | None = None) -> int:
    import numpy as np

    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--scores", required=True, help="npy file with raw scores")
    ap.add_argument("--popularity", required=True, help="npy file with training counts")
    ap.add_argument("--alpha", type=float, default=0.2)
    ap.add_argument("--out", default=None, help="optional npy path for corrected scores")
    args = ap.parse_args(argv)

    s = np.load(args.scores)
    p = np.load(args.popularity)
    rho_before = popularity_score_correlation(s, p)
    y = corrected_scores(s, p, alpha=args.alpha)
    rho_after = popularity_score_correlation(y, p)
    print(
        f"[popbias] n={s.size} alpha={args.alpha}  "
        f"rho(score, pop): {rho_before:+.3f} → {rho_after:+.3f}",
        flush=True,
    )
    if args.out:
        np.save(args.out, y)
        print(f"[popbias] wrote {args.out}", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
