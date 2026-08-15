"""Adversarial prose judge — single call, structured output.

Calls a Gradient (OpenAI-compatible) chat endpoint with the adversarial
editor prompt and returns the parsed list of flagged spans. This is the
unit the daily pipeline would eventually call between generation and a
rewrite pass; for now it is driven offline by eval_judge.py against
labeled fixtures.

Env:
  DO_GRADIENT_KEY   API key (required)
  JUDGE_BASE_URL    default https://inference.do-ai.run/v1
  JUDGE_MODEL       default kimi-k2.6
  JUDGE_TEMP        default 0.2
"""

from __future__ import annotations

import json
import os
from pathlib import Path

from openai import OpenAI

# Single source of truth: the same file the Go pipeline embeds via
# //go:embed (backend/internal/daily/adversarial_judge.txt). The harness
# tests exactly the prompt production runs — no second copy to drift.
REPO_ROOT = Path(__file__).resolve().parents[2]
PROMPT_PATH = REPO_ROOT / "backend" / "internal" / "daily" / "adversarial_judge.txt"
SYSTEM_PROMPT = PROMPT_PATH.read_text()

BASE_URL = os.getenv("JUDGE_BASE_URL", "https://inference.do-ai.run/v1")
MODEL = os.getenv("JUDGE_MODEL", "kimi-k2.6")
TEMPERATURE = float(os.getenv("JUDGE_TEMP", "0.2"))


def make_client() -> OpenAI:
    key = os.getenv("DO_GRADIENT_KEY")
    if not key:
        raise SystemExit("DO_GRADIENT_KEY not set (source ~/.config/digitalocean/gradient.env)")
    return OpenAI(base_url=BASE_URL.rstrip("/"), api_key=key)


def judge(client: OpenAI, essay: str, model: str = MODEL) -> dict:
    """Run the adversarial judge on one essay. Returns the parsed JSON
    object ({"flags": [...]}). Raises on transport errors; tolerates a
    model that wraps JSON in prose by extracting the first {...} block."""
    resp = client.chat.completions.create(
        model=model,
        temperature=TEMPERATURE,
        max_tokens=2000,
        response_format={"type": "json_object"},
        messages=[
            {"role": "system", "content": SYSTEM_PROMPT},
            {"role": "user", "content": essay},
        ],
    )
    raw = resp.choices[0].message.content or ""
    return _parse(raw)


def _parse(raw: str) -> dict:
    raw = raw.strip()
    try:
        return json.loads(raw)
    except json.JSONDecodeError:
        start, end = raw.find("{"), raw.rfind("}")
        if start != -1 and end > start:
            return json.loads(raw[start : end + 1])
        raise
