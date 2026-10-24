"""Integration tests of the PostgreSQL container: CDC settings and the four databases (design 6.2)."""

import psycopg
import pytest

from news.config import DATABASES

pytestmark = pytest.mark.integration


def test_wal_is_logical_so_cdc_can_decode_it(server: psycopg.Connection) -> None:
    """wal_level is logical and the slot may keep at most 1 GB of WAL."""
    assert server.execute("SHOW wal_level").fetchone() == ("logical",)
    assert server.execute("SHOW max_slot_wal_keep_size").fetchone() == ("1GB",)


def test_init_script_created_one_database_per_owner(server: psycopg.Connection) -> None:
    """newsroom, inference, airflow and mlflow exist after the first start."""
    names = {name for (name,) in server.execute("SELECT datname FROM pg_database")}
    assert set(DATABASES) <= names
