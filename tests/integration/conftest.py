"""Fixtures for Python tests that need the PostgreSQL and MinIO services of docker compose (make up).

The newsroom schema itself is owned and tested by the Go article-service
(services/article-service); Python only checks what its pipelines rely on.
Without a running server the tests skip.
"""

import os
from collections.abc import Iterator

import boto3
import psycopg
import pytest
from botocore.config import Config
from botocore.exceptions import BotoCoreError, ClientError

from news.config import MinioSettings, MissingSettingError, PostgresSettings


@pytest.fixture(scope="session")
def postgres() -> PostgresSettings:
    """Returns the server settings from the environment; skips when the server is unset or down."""
    try:
        settings = PostgresSettings.from_env(os.environ)
        psycopg.connect(settings.conninfo("postgres"), connect_timeout=3).close()
    except (MissingSettingError, psycopg.OperationalError) as error:
        pytest.skip(f"PostgreSQL is not available ({type(error).__name__}); run make up")
    return settings


@pytest.fixture
def server(postgres: PostgresSettings) -> Iterator[psycopg.Connection]:
    """Yields an autocommit connection to the maintenance database postgres."""
    with psycopg.connect(postgres.conninfo("postgres"), autocommit=True) as connection:
        yield connection


@pytest.fixture(scope="session")
def s3() -> object:
    """Returns a boto3 S3 client on MinIO from the environment; skips when MinIO is unset or down."""
    try:
        settings = MinioSettings.from_env(os.environ)
        client = boto3.client(
            "s3",
            endpoint_url=settings.endpoint,
            aws_access_key_id=settings.access_key,
            aws_secret_access_key=settings.secret_key,
            region_name="us-east-1",
            config=Config(connect_timeout=3, retries={"max_attempts": 1}),
        )
        client.list_buckets()
    except (MissingSettingError, BotoCoreError, ClientError) as error:
        pytest.skip(f"MinIO is not available ({type(error).__name__}); run make up")
    return client
