"""A toy features.author_stats for the Feast tests (design 5.3; section 21.7 of the lab-2 notes):
author profile/richard-partington with rows for 28.11 and 29.11, the partition of 29.11 written
twice as a rerun of build_features does, and the entity rows of examples A104 and B204."""

import shutil
from datetime import UTC, datetime
from pathlib import Path

import pandas as pd
import pyarrow as pa

from news.features.author_stats import AuthorStatsTable, share_column
from news.sections import SectionMap

AUTHOR = "profile/richard-partington"
CLASSES = SectionMap.load().classes
FEATURE_STORE_YAML = Path(__file__).resolve().parents[1] / "feature_repo" / "feature_store.yaml"


def stats_row(day: int, articles: int, business: float, table: AuthorStatsTable) -> pa.Table:
    """Returns one author_stats row for 00:00 of day day in November, all of it business but business."""
    shares = {share_column(c): 0.0 for c in CLASSES} | {share_column("business"): business, share_column("politics"): 1 - business}
    row = {"author_id": AUTHOR, "event_timestamp": datetime(2026, 11, day, tzinfo=UTC), "author_articles_30d": articles,
           **shares, "feature_version": "v1", "event_date": f"2026-11-{day}"}
    return pa.Table.from_pylist([row], schema=table.schema)


def write_toy_stats(table: AuthorStatsTable) -> None:
    """Writes 28.11 (6 articles, business 0.67), then 29.11 twice: a stale 0.99 replaced by 0.50."""
    table.overwrite("2026-11-28", stats_row(28, 6, 0.67, table))
    table.overwrite("2026-11-29", stats_row(29, 99, 0.99, table))
    table.overwrite("2026-11-29", stats_row(29, 6, 0.50, table))


def entity_df() -> pd.DataFrame:
    """A104 (28.11 09:10, between the rows of 28.11 and 29.11), B204 (29.11 10:15) and one example
    more than 48 h after the last row."""
    return pd.DataFrame({
        "author_id": [AUTHOR] * 3,
        "event_timestamp": pd.to_datetime(["2026-11-28T09:10Z", "2026-11-29T10:15Z", "2026-12-01T09:00Z"]),
        "example": ["A104", "B204", "late"],
    })


def feature_repo(tmp_path: Path) -> Path:
    """Returns a copy of feature_repo/feature_store.yaml in tmp_path, so registry and online store
    land there."""
    repo = tmp_path / "feature_repo"
    repo.mkdir()
    shutil.copy(FEATURE_STORE_YAML, repo / "feature_store.yaml")
    return repo
