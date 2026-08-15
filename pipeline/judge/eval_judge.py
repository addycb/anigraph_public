"""Offline harness: score the adversarial judge against labeled fixtures.

A judge can fail two ways, and we measure both:

  RECALL    Does it catch the real problems? (must_flag spans)
  PRECISION Does it leave the good lines alone? (must_not_touch spans)

A judge that flags everything has perfect recall and is useless, so a
must-not-touch hit is a hard failure, not a rounding error. We only count
a must-not-touch span as violated if the judge actually recommends
changing it (recommend_change=true) — flagging-but-leaving is allowed.

Run:
  source ~/.config/digitalocean/gradient.env
  python -m pipeline.judge.eval_judge            # all fixtures
  python -m pipeline.judge.eval_judge lain_ykk   # one fixture by id
  JUDGE_RUNS=3 python -m pipeline.judge.eval_judge   # repeat for stability
"""

from __future__ import annotations

import json
import os
import re
import sys
from pathlib import Path

from .judge import MODEL, judge, make_client

FIXTURES_DIR = Path(__file__).resolve().parent / "fixtures"


def _norm(s: str) -> str:
    return re.sub(r"\s+", " ", s).strip().lower()


def _overlaps(a: str, b: str) -> bool:
    """True if one normalized span contains the other — captures both
    'judge flagged a sub-clause of the labeled span' and 'judge engulfed
    the labeled span in a larger flag'."""
    na, nb = _norm(a), _norm(b)
    return na in nb or nb in na


def score_one(fixture: dict, result: dict) -> dict:
    flags = result.get("flags", [])
    changing = [f for f in flags if f.get("recommend_change", True)]

    # Recall: each must_flag caught by some flag whose span overlaps it.
    recall_rows = []
    for mf in fixture["must_flag"]:
        hit = next((f for f in flags if _overlaps(f.get("span", ""), mf["span"])), None)
        accepted = {mf["category"], *mf.get("alt_categories", [])}
        cat_ok = bool(hit) and hit.get("category") in accepted
        recall_rows.append({
            "span": mf["span"],
            "expected_category": mf["category"],
            "caught": bool(hit),
            "got_category": hit.get("category") if hit else None,
            "category_correct": cat_ok,
        })

    # Precision: must_not_touch spans the judge actually wants to change.
    precision_rows = []
    for span in fixture["must_not_touch"]:
        violator = next((f for f in changing if _overlaps(f.get("span", ""), span)), None)
        precision_rows.append({
            "span": span,
            "violated": bool(violator),
            "by": violator.get("span") if violator else None,
        })

    caught = sum(r["caught"] for r in recall_rows)
    cat_correct = sum(r["category_correct"] for r in recall_rows)
    violations = sum(r["violated"] for r in precision_rows)

    return {
        "recall": caught / len(recall_rows),
        "category_accuracy": cat_correct / len(recall_rows),
        "precision_violations": violations,
        "n_must_flag": len(recall_rows),
        "n_must_not_touch": len(precision_rows),
        "n_flags_total": len(flags),
        "recall_rows": recall_rows,
        "precision_rows": precision_rows,
    }


def _print_report(fid: str, run_idx: int, score: dict) -> None:
    print(f"\n=== {fid}  (run {run_idx})  model={MODEL} ===")
    print(f"recall: {score['recall']:.0%} ({sum(r['caught'] for r in score['recall_rows'])}/{score['n_must_flag']})"
          f"  category-acc: {score['category_accuracy']:.0%}"
          f"  precision-violations: {score['precision_violations']}/{score['n_must_not_touch']}"
          f"  (judge raised {score['n_flags_total']} flags)")
    print("  RECALL:")
    for r in score["recall_rows"]:
        mark = "OK " if r["caught"] else "MISS"
        cat = "" if not r["caught"] else (f"  [{r['got_category']}{'' if r['category_correct'] else ' != ' + r['expected_category']}]")
        print(f"    [{mark}] {r['span'][:60]}{cat}")
    bad = [r for r in score["precision_rows"] if r["violated"]]
    if bad:
        print("  PRECISION VIOLATIONS (good lines the judge wants to change):")
        for r in bad:
            print(f"    [X] {r['span'][:55]!r}  <-flagged as-> {r['by'][:55]!r}")
    else:
        print("  PRECISION: clean — left every must-not-touch span alone")


def main() -> int:
    wanted = set(sys.argv[1:])
    runs = int(os.getenv("JUDGE_RUNS", "1"))
    fixtures = []
    for p in sorted(FIXTURES_DIR.glob("*.json")):
        fx = json.loads(p.read_text())
        if not wanted or fx["id"] in wanted or p.stem in wanted:
            fixtures.append(fx)
    if not fixtures:
        print(f"no fixtures matched {wanted or '(all)'}", file=sys.stderr)
        return 2

    client = make_client()
    agg = {"recall": [], "precision_violations": [], "category_accuracy": []}
    for fx in fixtures:
        for i in range(runs):
            result = judge(client, fx["essay"])
            score = score_one(fx, result)
            _print_report(fx["id"], i + 1, score)
            agg["recall"].append(score["recall"])
            agg["precision_violations"].append(score["precision_violations"])
            agg["category_accuracy"].append(score["category_accuracy"])

    n = len(agg["recall"])
    print(f"\n=== AGGREGATE over {n} run(s) ===")
    print(f"mean recall:            {sum(agg['recall'])/n:.0%}")
    print(f"mean category accuracy: {sum(agg['category_accuracy'])/n:.0%}")
    print(f"mean precision viols:   {sum(agg['precision_violations'])/n:.2f} per run")
    # A judge is only shippable if it both catches problems AND spares voice.
    ok = (sum(agg["recall"]) / n) >= 0.75 and (sum(agg["precision_violations"]) / n) <= 0.5
    print(f"verdict: {'PASS — worth wiring into the pipeline' if ok else 'FAIL — tune the prompt before wiring in'}")
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
