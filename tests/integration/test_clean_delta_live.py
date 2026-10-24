"""clean.articles as a real Delta table on MinIO (plan 5.6): partition overwrite through the S3 API
with conditional PUT, and the DuckDB views over it. Uses its own prefix of the bucket lake,
removed at the end; needs make up."""

import os
import uuid
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta

import pytest

from news.cdc.transform import ArticleVersions
from news.clean import CleanArticlesTable, CleanCatalog
from news.lake import LAKE_BUCKET, delta_storage_options

pytestmark = pytest.mark.integration

H10 = datetime(2026, 11, 29, 10, tzinfo=UTC)


@pytest.fixture
def table(s3: object) -> Iterator[CleanArticlesTable]:
    """Yields clean.articles under a random test prefix and deletes its objects after."""
    prefix = f"_itest_clean_{uuid.uuid4().hex[:8]}"
    yield CleanArticlesTable(f"s3://{LAKE_BUCKET}/{prefix}/articles", delta_storage_options(os.environ))
    pages = s3.get_paginator("list_objects_v2").paginate(Bucket=LAKE_BUCKET, Prefix=prefix + "/")
    for item in (item for page in pages for item in page.get("Contents", [])):
        s3.delete_object(Bucket=LAKE_BUCKET, Key=item["Key"])


def raw(lsn: int, minute: int, version: str, op: str = "U") -> dict:
    """Returns one raw articles row of the article a."""
    return {"_lsn": f"0/{lsn:X}", "_end_lsn": f"0/{lsn + 1:X}", "_commit_ts": H10 + timedelta(minutes=minute),
            "_op": op, "id": "a", "author_id": "profile/a", "status": "draft", "lock_version": version,
            "created_at": "2026-11-29 10:00:00+00", "updated_at": "2026-11-29 10:00:00+00"}


def test_three_edits_are_three_versions_and_a_rerun_keeps_the_count(table: CleanArticlesTable) -> None:
    """An insert and two edits in one hour, merged twice on MinIO: three new rows, then none."""
    versions = ArticleVersions().build([raw(16, 1, "1", "I"), raw(32, 2, "2"), raw(48, 3, "3")], "2026-11-29T10")
    assert table.add(versions) == 3
    assert table.add(versions) == 0
    assert table.count() == 3 and table.partitions() == {"2026-11-29"}
    history = CleanCatalog(table).history("a")
    assert [v["lock_version"] for v in history] == [1, 2, 3]
