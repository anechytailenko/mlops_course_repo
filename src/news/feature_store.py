"""The Feast feature store of Newsroom on the lakehouse (design 5.3, 6.2; plan 6.1).

Feast reads features.author_stats with its DuckDB offline store, the one that reads a Delta table
through its log (the file offline store reads every Parquet file in the folder, including files a
partition overwrite has removed, and returns stale rows). DuckDB reaches MinIO through an S3 secret
created in memory on the DuckDB connection that ibis, and so Feast, uses by default: an adapter
around a Feast quirk, kept in this one module. The registry and the online store are local files in
feature_repo/data (the online store is used from Lab 4).

    python -m news.feature_store apply    register the definitions (make feast-apply)
    python -m news.feature_store list     what the registry holds (make feast-ls)
"""

import argparse
import os
import sys
from collections.abc import Mapping, Sequence
from pathlib import Path
from urllib.parse import urlparse

import ibis
from feast import FeatureStore

from news.config import MinioSettings
from news.features.author_stats import AUTHOR_STATS_URI, SECTION_MAP_PATH
from news.features.definitions import definitions
from news.sections import SectionMap

FEATURE_REPO = Path(__file__).resolve().parents[2] / "feature_repo"


class LakehouseFeatureStore:
    """Factory of a Feast FeatureStore whose offline store can read the bucket lake on MinIO, plus the
    two commands of the Makefile."""

    def __init__(self, repo: Path = FEATURE_REPO, minio: MinioSettings | None = None) -> None:
        """Takes the feature repository (feature_store.yaml) and the MinIO settings, or None for a
        repository whose tables are local folders (tests)."""
        self.repo = repo
        self.minio = minio

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ, repo: Path = FEATURE_REPO) -> "LakehouseFeatureStore":
        """The store of the real lakehouse, with MINIO_ENDPOINT, MINIO_ROOT_USER and MINIO_ROOT_PASSWORD."""
        return cls(repo, MinioSettings.from_env(env))

    def open(self) -> FeatureStore:
        """Registers the MinIO secret on the default DuckDB connection of ibis, then opens the store."""
        if self.minio is not None:
            ibis.set_backend(self._duckdb_with_secret(self.minio))
        return FeatureStore(repo_path=str(self.repo))

    def apply(self, classes: Sequence[str], uri: str = AUTHOR_STATS_URI) -> list[str]:
        """Registers the definitions for classes and the table at uri; returns their names."""
        objects = definitions(classes, uri)
        self.open().apply(objects)
        return [f"{type(o).__name__} {o.name}" for o in objects]

    @staticmethod
    def _duckdb_with_secret(minio: MinioSettings) -> object:
        """Returns an ibis DuckDB connection with an in-memory S3 secret for MinIO (never written to disk)."""
        endpoint = urlparse(minio.endpoint)
        connection = ibis.duckdb.connect()
        connection.raw_sql(
            "CREATE OR REPLACE SECRET lake_minio (TYPE s3, KEY_ID {key}, SECRET {secret}, ENDPOINT {host}, "
            "URL_STYLE 'path', USE_SSL {ssl}, REGION 'us-east-1')".format(
                key=_quote(minio.access_key), secret=_quote(minio.secret_key), host=_quote(endpoint.netloc),
                ssl="true" if endpoint.scheme == "https" else "false")
        )
        return connection


def _quote(value: str) -> str:
    """Returns value as a SQL string literal."""
    return "'" + value.replace("'", "''") + "'"


def main(argv: Sequence[str] | None = None) -> int:
    """Runs apply or list against the lakehouse on MinIO and prints the result."""
    parser = argparse.ArgumentParser(prog="python -m news.feature_store", description=__doc__.splitlines()[0])
    parser.add_argument("command", choices=["apply", "list"])
    args = parser.parse_args(argv)
    store = LakehouseFeatureStore.from_env(os.environ)
    if args.command == "apply":
        for name in store.apply(SectionMap.load(SECTION_MAP_PATH).classes):
            print("applied", name)
        return 0
    feast = store.open()
    for view in feast.list_feature_views():
        print(f"feature view {view.name}: ttl {view.ttl}, {len(view.features)} features, source {view.batch_source.path}")
    for service in feast.list_feature_services():
        print(f"feature service {service.name}: {[p.name for p in service.feature_view_projections]}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
