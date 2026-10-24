"""features.author_stats as a real Delta table on MinIO (plan 5.7): build_features on the toy
example through the S3 API, a rerun of the same day, and the view in the DuckDB catalog. Uses its
own prefix of the bucket lake, removed at the end; needs make up."""

import os
import uuid
from collections.abc import Iterator
from datetime import date

import pytest
from toy_newsroom import AUTHOR, earlier, load, story

from news.clean import CleanArticlesTable, CleanCatalog
from news.features.author_stats import AuthorStatsBuilder, AuthorStatsTable
from news.lake import LAKE_BUCKET, delta_storage_options
from news.sections import SectionMap

pytestmark = pytest.mark.integration


@pytest.fixture
def prefix(s3: object) -> Iterator[str]:
    """Yields a random test prefix of the bucket lake and deletes its objects after."""
    name = f"_itest_features_{uuid.uuid4().hex[:8]}"
    yield name
    pages = s3.get_paginator("list_objects_v2").paginate(Bucket=LAKE_BUCKET, Prefix=name + "/")
    for item in (item for page in pages for item in page.get("Contents", [])):
        s3.delete_object(Bucket=LAKE_BUCKET, Key=item["Key"])


def test_build_features_on_minio_is_idempotent_and_readable(prefix: str) -> None:
    """The toy clean.articles on MinIO gives one author row for 29.11 (0.50 business); built twice,
    the partition holds one row, and DuckDB reads it as features.author_stats."""
    options = delta_storage_options(os.environ)
    clean = CleanArticlesTable(f"s3://{LAKE_BUCKET}/{prefix}/clean/articles", options)
    load(clean, [*earlier(), *story()])
    stats = AuthorStatsTable(SectionMap.load().classes, f"s3://{LAKE_BUCKET}/{prefix}/features/author_stats", options)
    builder = AuthorStatsBuilder(clean, stats)
    assert builder.build(date(2026, 11, 29))["authors"] == 1
    assert builder.build(date(2026, 11, 29))["authors"] == 1
    catalog = CleanCatalog(clean).attach("features.author_stats", stats)
    assert catalog.rows("SELECT author_id, author_articles_30d, author_class_share_30d_business AS b, event_date "
                        "FROM features.author_stats") == [
        {"author_id": AUTHOR, "author_articles_30d": 6, "b": 0.5, "event_date": "2026-11-29"}]
