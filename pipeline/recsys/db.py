"""Database helpers for the UltraGCN pipeline."""

import psycopg2
import psycopg2.extras

from config import POSTGRES


def connect():
    """Create a new Postgres connection using shared config."""
    return psycopg2.connect(**POSTGRES)
