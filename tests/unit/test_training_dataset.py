"""Unit tests of news.features.training_dataset: the toy example of section 21.7 through a real
local Delta table and Feast's DuckDB offline store (point in time, TTL, staff, as_of guard)."""

import json
from datetime import date
from pathlib import Path

import pytest
from cdc_fakes import MemoryStore
from feast_toy import CLASSES, feature_repo
from toy_newsroom import AUTHOR, A, B, at, earlier, load, story, version

from news.cdc.raw import RawChangeWriter
from news.clean import CleanArticlesTable
from news.feature_store import LakehouseFeatureStore
from news.features.author_stats import AuthorStatsBuilder, AuthorStatsTable
from news.features.training_dataset import AsOfTooLateError, TrainingDatasetBuilder

UNSIGNED = "x/2026/nov/27/unsigned"


def complete_hour(raw: RawChangeWriter, hour: int, articles: int) -> None:
    """Writes the manifest of raw hour 29.11 hour:00 with articles changes of articles."""
    tables = {"articles": {"rows": articles}} if articles else {}
    raw.store.put(raw.manifest_key(at(29, hour)), json.dumps({"tables": tables}).encode(), "application/json")


@pytest.fixture
def builder(tmp_path: Path) -> TrainingDatasetBuilder:
    """clean.articles with the toy story and one staff article that arrived with raw hour 29.11
    09:00; raw also holds the empty hour 10:00; author_stats for 27.11-29.11; Feast applied over it
    in tmp_path."""
    clean = CleanArticlesTable(str(tmp_path / "clean"))
    unsigned = version(UNSIGNED, 70, "U", at(27, 9), "published", "sport", at(27, 9), author="staff",
                       hour="2026-11-29T09")
    load(clean, [*earlier(), *story(), unsigned])
    table = AuthorStatsTable(CLASSES, str(tmp_path / "author_stats"))
    AuthorStatsBuilder(clean, table).build_days([date(2026, 11, d) for d in (27, 28, 29)])
    store = LakehouseFeatureStore(feature_repo(tmp_path))
    store.apply(CLASSES, table.uri)
    raw = RawChangeWriter(MemoryStore())
    complete_hour(raw, 9, 1)
    complete_hour(raw, 10, 0)
    return TrainingDatasetBuilder(raw, clean, store.open())


def test_an_example_between_two_rows_gets_the_earlier_one(builder: TrainingDatasetBuilder) -> None:
    """A (asked 27.11 10:06) and B (27.11 14:01) lie between the rows of 27.11 and 28.11: both get
    27.11 (4 articles, business 0.75), not 29.11, which already counts their own labels."""
    frame = builder.build(at(29, 10)).set_index("article_id")
    for article in (A, B):
        assert frame.at[article, "author_articles_30d"] == 4
        assert frame.at[article, "author_class_share_30d_business"] == pytest.approx(0.75)
    assert (frame.at[A, "label"], frame.at[B, "label"]) == ("politics", "screen")


def test_rows_equal_entity_df_and_missing_features_stay_empty(builder: TrainingDatasetBuilder) -> None:
    """One row per example; staff and the earlier articles (their examples are older than the
    first row by more than the TTL) keep their row with empty author features."""
    frame = builder.build(at(29, 10))
    assert len(frame) == len(builder.examples.build(at(29, 10))) == 7
    empty = set(frame.loc[frame.author_articles_30d.isna(), "article_id"])
    assert empty == {UNSIGNED, "old/1", "old/2", "old/3", "old/4"}
    assert set(frame.author_id) == {AUTHOR, "staff"}


def test_as_of_defaults_to_the_last_loaded_hour_and_cannot_pass_it(builder: TrainingDatasetBuilder) -> None:
    """The newest raw hour, 10:00, has no changes and still counts: the default as_of is 11:00; a
    later as_of is refused."""
    assert builder.loaded_until() == at(29, 11)
    assert len(builder.build()) == 7
    with pytest.raises(AsOfTooLateError):
        builder.build(at(29, 12))


def test_an_hour_with_changes_not_in_clean_ends_the_loaded_time(builder: TrainingDatasetBuilder) -> None:
    """Raw hour 11:00 has article changes that load has not put into clean: loading ends at 11:00."""
    complete_hour(builder.raw, 11, 2)
    assert builder.loaded_until() == at(29, 11)
