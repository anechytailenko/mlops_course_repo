"""Object storage of the lakehouse: the bucket lake on MinIO (design 5.2 and 6.2).

S3Store hides boto3 behind a few calls. put_once is the storage side of "raw is written once": a
conditional PUT (If-None-Match: *) that MinIO and S3 refuse with 412 when the key exists, so even
two writers at once cannot overwrite a partition. put overwrites, for staging files between tasks.
delta_storage_options gives the same bucket to the deltalake writer of clean and features.
"""

import os
from collections.abc import Mapping
from typing import Protocol

import boto3
from botocore.config import Config
from botocore.exceptions import ClientError

from news.config import MinioSettings

LAKE_BUCKET = "lake"


class ObjectStore(Protocol):
    """What the pipeline needs from object storage; S3Store implements it, tests pass a fake."""

    def exists(self, key: str) -> bool:
        """Returns whether the object key exists."""

    def put_once(self, key: str, data: bytes, content_type: str) -> bool:
        """Writes the object unless it exists; returns False (and writes nothing) if it does."""

    def put(self, key: str, data: bytes, content_type: str) -> None:
        """Writes the object, replacing it if it exists."""

    def get(self, key: str) -> bytes | None:
        """Returns the object's bytes, or None if it does not exist."""

    def keys(self, prefix: str) -> list[str]:
        """Returns the keys under prefix, sorted."""

    def delete(self, keys: list[str]) -> int:
        """Deletes the objects keys and returns how many were deleted."""


class S3Store:
    """Adapter over one bucket of an S3 API (MinIO locally, S3 / GCS / Blob in the cloud)."""

    def __init__(self, client: object, bucket: str = LAKE_BUCKET) -> None:
        """Takes a boto3 S3 client and the bucket name."""
        self._s3 = client
        self.bucket = bucket

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ, bucket: str = LAKE_BUCKET) -> "S3Store":
        """Builds the client from MINIO_ENDPOINT, MINIO_ROOT_USER and MINIO_ROOT_PASSWORD."""
        settings = MinioSettings.from_env(env)
        client = boto3.client(
            "s3",
            endpoint_url=settings.endpoint,
            aws_access_key_id=settings.access_key,
            aws_secret_access_key=settings.secret_key,
            region_name="us-east-1",
            config=Config(connect_timeout=5, retries={"max_attempts": 3}),
        )
        return cls(client, bucket)

    def exists(self, key: str) -> bool:
        """Returns whether key exists (HEAD request)."""
        try:
            self._s3.head_object(Bucket=self.bucket, Key=key)
        except ClientError as error:
            if error.response["Error"]["Code"] in ("404", "NoSuchKey", "NotFound"):
                return False
            raise
        return True

    def put_once(self, key: str, data: bytes, content_type: str) -> bool:
        """Conditional PUT with If-None-Match: *; returns False when the key already exists."""
        try:
            self._s3.put_object(Bucket=self.bucket, Key=key, Body=data, ContentType=content_type, IfNoneMatch="*")
        except ClientError as error:
            if error.response["Error"]["Code"] in ("PreconditionFailed", "412"):
                return False
            raise
        return True

    def put(self, key: str, data: bytes, content_type: str) -> None:
        """Plain PUT: writes or replaces the object."""
        self._s3.put_object(Bucket=self.bucket, Key=key, Body=data, ContentType=content_type)

    def get(self, key: str) -> bytes | None:
        """Returns the object's bytes, or None for a missing key."""
        try:
            return self._s3.get_object(Bucket=self.bucket, Key=key)["Body"].read()
        except ClientError as error:
            if error.response["Error"]["Code"] in ("NoSuchKey", "404"):
                return None
            raise

    def keys(self, prefix: str) -> list[str]:
        """Lists every key under prefix, following pagination."""
        pages = self._s3.get_paginator("list_objects_v2").paginate(Bucket=self.bucket, Prefix=prefix)
        return sorted(item["Key"] for page in pages for item in page.get("Contents", []))


    def delete(self, keys: list[str]) -> int:
        """Deletes the objects keys, 1000 per request (the S3 limit), and returns the count."""
        for start in range(0, len(keys), 1000):
            batch = [{"Key": key} for key in keys[start:start + 1000]]
            self._s3.delete_objects(Bucket=self.bucket, Delete={"Objects": batch, "Quiet": True})
        return len(keys)


def delta_storage_options(env: Mapping[str, str] = os.environ) -> dict[str, str]:
    """Returns the deltalake storage options for MinIO: endpoint, root credentials, plain HTTP, and
    conditional PUT by ETag, so two commits of one table version cannot both succeed."""
    settings = MinioSettings.from_env(env)
    return {
        "AWS_ENDPOINT_URL": settings.endpoint,
        "AWS_ACCESS_KEY_ID": settings.access_key,
        "AWS_SECRET_ACCESS_KEY": settings.secret_key,
        "AWS_REGION": "us-east-1",
        "AWS_ALLOW_HTTP": "true",
        "AWS_CONDITIONAL_PUT": "etag",
    }
