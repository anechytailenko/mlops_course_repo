"""Unit tests of news.idempotency: the counts of one hour in the three layers, and their comparison
before and after a rerun of transform, load and build_features."""

import dataclasses
from datetime import UTC, date, datetime, timedelta
from pathlib import Path

import pytest
from cdc_fakes import MemoryStore, article_life

from news.cdc.pgoutput import PgOutputDecoder
from news.cdc.raw import RawChangeWriter
from news.cdc.transform import CleanArticlesJob
from news.clean import CleanArticlesTable
from news.features.author_stats import AuthorStatsBuilder, AuthorStatsTable
from news.idempotency import LayerCounter, compare
from news.sections import SectionMap

H10 = datetime(2026, 11, 29, 10, tzinfo=UTC)


def run_hour(store: MemoryStore, raw: RawChangeWriter, clean: CleanArticlesTable, stats: AuthorStatsTable) -> None:
    """Runs transform, load and build_features of hour 10, as one DAG run does after extract."""
    job = CleanArticlesJob(raw, store, clean)
    job.transform(H10)
    job.load(H10)
    AuthorStatsBuilder(clean, stats).build(date(2026, 11, 29))


@pytest.fixture
def world(tmp_path: Path) -> tuple:
    """Hour 10 in raw (one article: I, U, U, D) and its empty clean and author_stats tables."""
    store = MemoryStore()
    raw = RawChangeWriter(store)
    times = [H10 + timedelta(minutes=m) for m in (1, 2, 3, 4)]
    raw.write_hour(H10, [dataclasses.replace(r, table="articles") for r in PgOutputDecoder().decode(article_life(*times))])
    clean = CleanArticlesTable(str(tmp_path / "clean"))
    stats = AuthorStatsTable(SectionMap.load().classes, str(tmp_path / "author_stats"))
    return store, raw, clean, stats


def test_a_rerun_writes_again_and_leaves_the_same_rows(world: tuple) -> None:
    """The second run commits a new author_stats version (the partition is overwritten), but every row
    count is the same."""
    counter = LayerCounter(*world[1:])
    run_hour(*world)
    first = counter.count(H10)
    run_hour(*world)
    second = counter.count(H10)
    assert first.raw == {"articles": 4} and first.clean_ingested == 4 and first.features_version == 0
    assert second.features_version > first.features_version
    assert compare(first.rows(), second) == []


def test_a_changed_count_is_reported(world: tuple) -> None:
    """A saved count that differs from the new one is named with both values."""
    run_hour(*world)
    counts = LayerCounter(*world[1:]).count(H10)
    saved = {**counts.rows(), "clean_ingested": 3}
    assert compare(saved, counts) == ["clean_ingested: before 3, after 4"]


def test_an_hour_missing_from_raw_is_an_error(world: tuple) -> None:
    """Counting an hour extract never wrote says so instead of printing zeros."""
    with pytest.raises(ValueError, match="not in raw"):
        LayerCounter(*world[1:]).count(H10 + timedelta(hours=1))
