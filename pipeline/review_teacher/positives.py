"""Positive-pair sampler for contrastive training.

Three supervision modes:

  colist        Neighbors from user_anime_list co-occurrence. Built by
                build_positives.py into colist_positives.json. This is the
                retrieval-quality signal (RecSys'25: Fukumoto et al., Rakuten
                CCE). Falls back to franchise → self when no neighbor exists.

  franchise     Same franchise_id siblings. Cheap, but encodes IP structure
                more than user-perceived similarity.

  unsupervised  Always self-pair; the encoder's dropout provides two views
                (SimCSE).

Negatives are in-batch + optional uniform-random negatives (added at the
trainer layer, not here).
"""

from __future__ import annotations

import json
import random
from collections import defaultdict
from pathlib import Path
from typing import Iterable, Iterator


def load_corpus(path: str | Path) -> list[dict]:
    out: list[dict] = []
    with open(path) as f:
        for line in f:
            line = line.strip()
            if line:
                out.append(json.loads(line))
    return out


def build_franchise_index(records: Iterable[dict]) -> dict[int, list[int]]:
    idx: dict[int, list[int]] = defaultdict(list)
    for i, r in enumerate(records):
        fid = r.get("franchise_id")
        if fid is None:
            continue
        idx[int(fid)].append(i)
    return idx


def load_colist_index(
    path: str | Path, id_to_row: dict[int, int]
) -> dict[int, list[int]]:
    """Read colist_positives.json and translate anime_id → corpus row index.

    Unknown ids (anime not in the corpus) are silently dropped; anime with
    no remaining neighbors are also dropped and will fall back to
    franchise/self in PairSampler.
    """
    raw = json.loads(Path(path).read_text())
    out: dict[int, list[int]] = {}
    for k, neighbors in raw.items():
        src = id_to_row.get(int(k))
        if src is None:
            continue
        translated = [id_to_row[nid] for nid in neighbors if nid in id_to_row]
        if translated:
            out[src] = translated
    return out


class PairSampler:
    """Yields (anchor_idx, positive_idx) integer pairs forever."""

    def __init__(
        self,
        records: list[dict],
        supervision: str = "colist",
        seed: int = 42,
        colist_path: str | Path | None = None,
    ):
        self.records = records
        self.supervision = supervision
        self.rng = random.Random(seed)

        id_to_row = {int(r["anime_id"]): i for i, r in enumerate(records)}
        self.franchise = build_franchise_index(records)
        self.colist: dict[int, list[int]] = {}
        if supervision == "colist":
            if colist_path is None:
                raise ValueError(
                    "supervision=colist requires colist_path to a JSON built by "
                    "build_positives.py"
                )
            self.colist = load_colist_index(colist_path, id_to_row)
            print(
                f"[positives] colist index: {len(self.colist):,}/{len(records):,} "
                f"anime have co-list neighbors",
                flush=True,
            )

    def positive_for(self, i: int) -> int:
        if self.supervision == "colist":
            nbrs = self.colist.get(i)
            if nbrs:
                return self.rng.choice(nbrs)
            # fall through to franchise
        if self.supervision in ("franchise", "colist"):
            fid = self.records[i].get("franchise_id")
            if fid is not None:
                siblings = self.franchise.get(int(fid), [])
                if len(siblings) > 1:
                    j = self.rng.choice(siblings)
                    if j == i and len(siblings) > 1:
                        j = self.rng.choice([s for s in siblings if s != i])
                    return j
        # SimCSE fallback: same index → second dropout view in-model.
        return i

    def epoch(self, shuffle: bool = True) -> Iterator[tuple[int, int]]:
        order = list(range(len(self.records)))
        if shuffle:
            self.rng.shuffle(order)
        for i in order:
            yield i, self.positive_for(i)
