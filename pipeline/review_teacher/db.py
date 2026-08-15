"""Postgres helpers for the review-teacher pipeline.

Kept as a thin module so we can import standalone (the parent pipeline
and recsys packages have their own db.py with different dependencies).
"""

from __future__ import annotations

import psycopg2
import psycopg2.extras

from .config import postgres_dsn


def connect():
    return psycopg2.connect(**postgres_dsn())
