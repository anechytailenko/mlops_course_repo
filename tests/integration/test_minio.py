"""Integration test: the one-shot job minio-buckets created every bucket of design 6.2 (make up)."""

import pytest

from news.config import BUCKETS

pytestmark = pytest.mark.integration


def test_every_bucket_exists(s3: object) -> None:
    """lake, dvc, mlflow and media are on MinIO after make up."""
    names = {bucket["Name"] for bucket in s3.list_buckets()["Buckets"]}
    assert set(BUCKETS) <= names, f"missing buckets: {sorted(set(BUCKETS) - names)}"


def test_lake_bucket_round_trips_an_object(s3: object) -> None:
    """An object written to lake reads back unchanged, then is removed."""
    key = "_tests/round-trip.txt"
    s3.put_object(Bucket="lake", Key=key, Body=b"newsroom")
    try:
        assert s3.get_object(Bucket="lake", Key=key)["Body"].read() == b"newsroom"
    finally:
        s3.delete_object(Bucket="lake", Key=key)
