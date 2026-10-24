"""Unit tests of news.features.definitions and news.feature_store: the Feast objects, and a
point-in-time retrieval over a local Delta table with the DuckDB offline store."""

from datetime import timedelta
from pathlib import Path

from feast.data_format import DeltaFormat
from feast_toy import CLASSES, entity_df, feature_repo, write_toy_stats

from news.feature_store import LakehouseFeatureStore
from news.features.author_stats import AuthorStatsTable, share_column
from news.features.definitions import FEATURE_SERVICE, definitions


def test_definitions_match_the_feature_table() -> None:
    """One entity on author_id; a Delta source without an endpoint override; 11 features (the count,
    9 shares, feature_version) with a TTL of 48 h; one feature service over the view."""
    author, source, view, service = definitions(CLASSES)
    assert author.join_key == "author_id" and isinstance(source.file_format, DeltaFormat)
    assert source.path == "s3://lake/features/author_stats" and not source.s3_endpoint_override
    assert view.ttl == timedelta(hours=48) and len(view.features) == 11
    assert {f.name for f in view.features} >= {"author_articles_30d", share_column("science-tech"), "feature_version"}
    assert service.name == FEATURE_SERVICE and [p.name for p in service.feature_view_projections] == ["author_stats"]


def test_point_in_time_retrieval_reads_the_delta_log(tmp_path: Path) -> None:
    """A104 gets the earlier row (28.11), B204 the row of 29.11 as rewritten (0.50, not the stale
    0.99 file a rerun left behind), the late example nothing (older than the TTL)."""
    table = AuthorStatsTable(CLASSES, str(tmp_path / "author_stats"))
    write_toy_stats(table)
    store = LakehouseFeatureStore(feature_repo(tmp_path))
    store.apply(CLASSES, table.uri)
    feast = store.open()
    rows = feast.get_historical_features(entity_df=entity_df(), features=feast.get_feature_service(FEATURE_SERVICE)).to_df()
    got = {r.example: (r.author_articles_30d, r.author_class_share_30d_business) for r in rows.itertuples()}
    assert got["A104"] == (6, 0.67) and got["B204"] == (6, 0.50)
    assert rows.loc[rows.example == "late", "author_articles_30d"].isna().all()
