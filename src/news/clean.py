"""The clean layer: the Delta table clean.articles and its DuckDB view (design 5.2; plan 5.6).

clean.articles holds one row per committed version of an article. The table is the history
itself: the versions of an article in commit_lsn order. Two clocks (design 5.2, decided
2026-11-30): valid_from is the event time of the version (updated_at of the row: Guardian time for
a replayed article, real time for a live one) and places the row in partition event_date
(YYYY-MM-DD of valid_from), like date=D of the corpus; committed_at and ingested_hour (the raw
hour, or "snapshot") say when it reached the WAL and the lakehouse. load merges on
(event_date, article_id, version_id): a version is immutable, so a rerun inserts nothing.
"""

import os
from collections.abc import Mapping

import duckdb
import pyarrow as pa

from news.delta import PartitionedDeltaTable
from news.lake import LAKE_BUCKET, delta_storage_options

CLEAN_ARTICLES_URI = f"s3://{LAKE_BUCKET}/clean/articles"
SNAPSHOT = "snapshot"

ARTICLES_SCHEMA = pa.schema([
    pa.field("article_id", pa.string(), nullable=False),
    pa.field("version_id", pa.int64(), nullable=False),
    pa.field("commit_lsn", pa.int64(), nullable=False),
    pa.field("lsn", pa.string(), nullable=False),
    pa.field("op", pa.string(), nullable=False),
    pa.field("valid_from", pa.timestamp("us", "UTC"), nullable=False),
    pa.field("committed_at", pa.timestamp("us", "UTC"), nullable=False),
    pa.field("ingested_hour", pa.string(), nullable=False),
    pa.field("is_deleted", pa.bool_(), nullable=False),
    pa.field("author_id", pa.string()),
    pa.field("status", pa.string()),
    pa.field("headline", pa.string()),
    pa.field("standfirst", pa.string()),
    pa.field("body", pa.string()),
    pa.field("suggested_section", pa.string()),
    pa.field("suggestion_model_version", pa.string()),
    pa.field("suggestion_shown", pa.bool_()),
    pa.field("suggested_at", pa.timestamp("us", "UTC")),
    pa.field("section_id", pa.string()),
    pa.field("published_by", pa.string()),
    pa.field("published_at", pa.timestamp("us", "UTC")),
    pa.field("lock_version", pa.int64()),
    pa.field("created_at", pa.timestamp("us", "UTC")),
    pa.field("updated_at", pa.timestamp("us", "UTC")),
    pa.field("replayed", pa.bool_()),
    pa.field("event_date", pa.string(), nullable=False),
])
VERSION_KEY = ("article_id", "version_id")

class CleanArticlesTable(PartitionedDeltaTable):
    """The Delta table clean.articles: partition event_date, written by merge on the version key."""

    def __init__(self, uri: str = CLEAN_ARTICLES_URI, storage_options: Mapping[str, str] | None = None) -> None:
        """Takes the table location (s3://… or a local folder in tests) and the storage options."""
        super().__init__(uri, ARTICLES_SCHEMA, "event_date", storage_options)

    def add(self, versions: pa.Table) -> int:
        """Inserts the versions not in the table yet; returns how many were new."""
        return self.merge(versions, VERSION_KEY)

    def ingested(self, label: str) -> int:
        """Returns the number of versions that arrived with raw hour label (or the snapshot)."""
        return self.count_where("ingested_hour", label)

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ) -> "CleanArticlesTable":
        """The table on MinIO, with the credentials of MINIO_*."""
        return cls(CLEAN_ARTICLES_URI, delta_storage_options(env))


class CleanCatalog:
    """A DuckDB connection over the lakehouse: clean.articles, plus any table attached by name (such
    as features.author_stats). Nothing is copied: DuckDB scans the Parquet files of Delta. The
    session time zone is UTC, so times come back as they are stored."""

    def __init__(self, articles: CleanArticlesTable) -> None:
        """Takes the clean.articles table; an empty table gives an empty view with the same columns."""
        self.connection = duckdb.connect()
        self.connection.execute("SET TimeZone = 'UTC'")
        self.attach("clean.articles", articles)

    def attach(self, name: str, table: PartitionedDeltaTable) -> "CleanCatalog":
        """Makes the Delta table readable as the view name (schema.table) and returns the catalog."""
        schema, view = name.split(".")
        source = f"_{schema}_{view}"
        self.connection.register(source, table.arrow())
        self.connection.execute(f"CREATE SCHEMA IF NOT EXISTS {schema}")
        self.connection.execute(f"CREATE OR REPLACE VIEW {name} AS SELECT * FROM {source}")
        return self

    def arrow(self, query: str, parameters: object = None) -> pa.Table:
        """Runs a query and returns its result as an Arrow table."""
        return self.connection.sql(query, params=parameters).to_arrow_table()

    def rows(self, query: str, parameters: list | None = None) -> list[dict]:
        """Runs a query and returns its rows as dicts."""
        result = self.connection.execute(query, parameters or [])
        names = [column[0] for column in result.description]
        return [dict(zip(names, row, strict=True)) for row in result.fetchall()]

    def history(self, article_id: str) -> list[dict]:
        """Returns the versions of one article in commit order, valid_to computed from the next one
        (never stored); the last one, without valid_to, is the current state."""
        return self.rows(
            "SELECT version_id, lsn, op, status, section_id, lock_version, valid_from, "
            "lead(valid_from) OVER (ORDER BY commit_lsn, version_id) AS valid_to, committed_at, ingested_hour, "
            "event_date, is_deleted FROM clean.articles WHERE article_id = ? ORDER BY commit_lsn, version_id",
            [article_id],
        )
