"""Feast over a Delta table on MinIO (plan 6.1): the DuckDB offline store reaches the bucket lake
through the in-memory secret of news.feature_store. Uses its own prefix, removed at the end; needs
make up."""

import os
import uuid
from collections.abc import Iterator
from pathlib import Path

import pytest
from feast_toy import CLASSES, entity_df, feature_repo, write_toy_stats

from news.feature_store import LakehouseFeatureStore
from news.features.author_stats import AuthorStatsTable
from news.features.definitions import FEATURE_SERVICE
from news.lake import LAKE_BUCKET, delta_storage_options

pytestmark = pytest.mark.integration


@pytest.fixture
def prefix(s3: object) -> Iterator[str]:
    """Yields a random test prefix of the bucket lake and deletes its objects after."""
    name = f"_itest_feast_{uuid.uuid4().hex[:8]}"
    yield name
    pages = s3.get_paginator("list_objects_v2").paginate(Bucket=LAKE_BUCKET, Prefix=name + "/")
    for item in (item for page in pages for item in page.get("Contents", [])):
        s3.delete_object(Bucket=LAKE_BUCKET, Key=item["Key"])


def test_point_in_time_retrieval_from_minio(prefix: str, tmp_path: Path) -> None:
    """The toy author_stats on MinIO: A104 gets the row of 28.11, B204 the rewritten row of 29.11."""
    table = AuthorStatsTable(CLASSES, f"s3://{LAKE_BUCKET}/{prefix}/author_stats", delta_storage_options(os.environ))
    write_toy_stats(table)
    store = LakehouseFeatureStore.from_env(os.environ, feature_repo(tmp_path))
    store.apply(CLASSES, table.uri)
    feast = store.open()
    rows = feast.get_historical_features(entity_df=entity_df(), features=feast.get_feature_service(FEATURE_SERVICE)).to_df()
    got = {r.example: r.author_class_share_30d_business for r in rows.itertuples()}
    assert got["A104"] == 0.67 and got["B204"] == 0.50
