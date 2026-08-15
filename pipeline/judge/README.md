# Adversarial prose judge

A single-call adversarial editor for the daily recommendation essays. It
sits (eventually) between **generation** and a **rewrite** pass: given an
essay, it returns a list of flagged spans — spoilers, interpretations
passed off as plot fact, overclaims, and forced parallels — each with a
tone-preserving rewrite.

This directory is **offline-first**: before wiring the judge into the Go
daily pipeline (`backend/internal/daily/`), we test it against
hand-labeled fixtures so we know it earns its tokens. The generator runs
on Kimi K2.6 through DO Gradient, which has an account-wide ~6M tokens/day
cap, so a judge pass competes with generation for real budget — "does it
work" is a measurable question, not a rhetorical one.

## Design

One judge call, multiple axes via structured output — **not** three
separate judge prompts. The three failure categories overlap heavily
("debugging her family out of existence" is at once a spoiler, an
interpretation, and an overclaim), so three judges would each flag it
from their angle and you'd reconcile three reports. Instead: one
adversarial prompt, one row per flagged span, a `category` enum.

The prompt carries a **counterweight against over-flagging**. An
adversarial judge told only to find problems will find them — including
in the best lines. So every flag must declare `style_cost` (what's lost
if changed) and `would_mislead` (whether a knowledgeable fan is actually
misled, vs. merely that the phrasing is interpretive). Bold-but-fair
voice is left alone.

Categories: `SPOILER | INTERPRETATION | OVERCLAIM | FALSE_SYMMETRY`.

## Why both recall and precision

A judge fails two ways and we score both:

- **Recall** — catches the real problems (`must_flag` spans).
- **Precision** — leaves the good lines alone (`must_not_touch` spans).

A judge that flags everything has perfect recall and is useless, so a
must-not-touch hit is a hard failure. We only count it as a violation if
the judge actually wants to *change* the span (`recommend_change: true`);
flagging-but-sparing is allowed.

The Lain/YKK fixture encodes the tension deliberately: the strongest line
("Where Lain shatters… Alpha brews through it") must survive, but the
embedded clause "the revelation that identity is transferable" is an
interpretation the judge should flag — i.e. span-level surgery, not
nuking the whole sentence.

## Layout

```
fixtures/lain_ykk.json          hand-labeled golden case (human 8.5/9 read)
judge.py                        single judge call -> {"flags": [...]}
eval_judge.py                   harness: recall / precision / category scoring
```

The system prompt is NOT here. It lives at
`backend/internal/daily/adversarial_judge.txt` and is the single source
of truth: the Go pipeline embeds it via `//go:embed`, and `judge.py`
reads the same file. Editing the prompt means editing that one file —
the harness then tests exactly what production runs, with no second copy
to drift.

## Run

```sh
source ~/.config/digitalocean/gradient.env      # DO_GRADIENT_KEY
python -m pipeline.judge.eval_judge             # all fixtures, 1 run
python -m pipeline.judge.eval_judge lain_ykk    # one fixture by id
JUDGE_RUNS=3 python -m pipeline.judge.eval_judge  # repeat for stability
```

Env knobs: `JUDGE_MODEL` (default `kimi-k2.6`), `JUDGE_TEMP` (0.2),
`JUDGE_BASE_URL` (Gradient inference endpoint).

The harness exits non-zero unless mean recall ≥ 75% **and** mean
precision violations ≤ 0.5/run — the bar for "worth wiring into the
pipeline."

## Adding fixtures

Every new daily essay you hand-label is another data point. Copy
`fixtures/lain_ykk.json`, paste the essay, and list `must_flag` (with
category + rationale) and `must_not_touch` spans verbatim. `Pair`
artifacts are the highest-yield: `systemPromptPair` instructs the model
to "argue they're spiritually close despite looking nothing alike,"
which structurally manufactures the FALSE_SYMMETRY overclaim — so that's
where the judge should fire most, and where the fixtures matter most.
