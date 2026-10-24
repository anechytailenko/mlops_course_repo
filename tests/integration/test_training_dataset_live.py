"""training_dataset on the real lakehouse (plan 6.3): model v1 at as_of = 2026-10-01 has exactly
the rows of its entity_df, and most examples get author features. Read only; needs make up, make
feast-apply and a replayed newsroom, otherwise skipped."""

import os
from datetime import UTC, datetime

import pytest

from news.cdc.raw import RawChangeWriter
from news.clean import CleanArticlesTable
from news.feature_store import FEATURE_REPO, LakehouseFeatureStore
from news.features.training_dataset import TrainingDatasetBuilder
from news.lake import S3Store

pytestmark = pytest.mark.integration


def test_model_v1_training_dataset_has_one_row_per_example() -> None:
    """Every example of entity_df(as_of) is one row; author features are joined for most of them."""
    if not (FEATURE_REPO / "data" / "registry.db").exists():
        pytest.skip("no Feast registry: run make feast-apply")
    builder = TrainingDatasetBuilder(RawChangeWriter(S3Store.from_env(os.environ)), CleanArticlesTable.from_env(os.environ),
                                     LakehouseFeatureStore.from_env(os.environ).open())
    as_of = datetime(2026, 10, 1, tzinfo=UTC)
    examples = builder.examples.build(as_of)
    if examples.empty:
        pytest.skip("clean.articles holds no publication: run Init OLTP, Init lakehouse and Publish all")
    frame = builder.build(as_of)
    assert len(frame) == len(examples) and set(frame.article_id) == set(examples.article_id)
    assert frame.author_articles_30d.notna().mean() > 0.5
