"""Unit tests for news.config: settings from a mapping, defaults, and no password leaks."""

import pytest
from psycopg.conninfo import conninfo_to_dict

from news.config import (
    MinioSettings,
    MissingSettingError,
    PostgresSettings,
)

ENV = {"POSTGRES_USER": "admin", "POSTGRES_PASSWORD": "s3cret value"}


def test_defaults_to_localhost_and_standard_port() -> None:
    """Host and port fall back to localhost:5432 when only credentials are set."""
    settings = PostgresSettings.from_env(ENV)
    assert (settings.host, settings.port) == ("localhost", 5432)


def test_reads_host_and_port_from_environment() -> None:
    """Explicit POSTGRES_HOST and POSTGRES_PORT override the defaults."""
    settings = PostgresSettings.from_env({**ENV, "POSTGRES_HOST": "postgres", "POSTGRES_PORT": "6543"})
    assert (settings.host, settings.port) == ("postgres", 6543)


def test_missing_credentials_name_the_variables() -> None:
    """An empty password and a missing user are reported by variable name."""
    with pytest.raises(MissingSettingError, match="POSTGRES_USER, POSTGRES_PASSWORD"):
        PostgresSettings.from_env({"POSTGRES_PASSWORD": ""})


def test_password_is_hidden_in_repr() -> None:
    """The settings repr does not contain the password."""
    assert "s3cret" not in repr(PostgresSettings.from_env(ENV))


def test_conninfo_targets_the_database_and_keeps_special_characters() -> None:
    """The connection string names the database and quotes a password with a space correctly."""
    parts = conninfo_to_dict(PostgresSettings.from_env(ENV).conninfo("inference"))
    assert (parts["dbname"], parts["password"], parts["port"]) == ("inference", "s3cret value", "5432")


MINIO_ENV = {"MINIO_ROOT_USER": "lake-admin", "MINIO_ROOT_PASSWORD": "minio-s3cret"}


def test_minio_defaults_to_local_endpoint() -> None:
    """The endpoint falls back to the port published by docker compose."""
    assert MinioSettings.from_env(MINIO_ENV).endpoint == "http://localhost:9000"


def test_minio_reads_endpoint_from_environment() -> None:
    """MINIO_ENDPOINT overrides the default, e.g. http://minio:9000 inside compose."""
    assert MinioSettings.from_env({**MINIO_ENV, "MINIO_ENDPOINT": "http://minio:9000"}).endpoint == "http://minio:9000"


def test_minio_missing_credentials_name_the_variables() -> None:
    """Empty root credentials are reported by variable name."""
    with pytest.raises(MissingSettingError, match="MINIO_ROOT_USER, MINIO_ROOT_PASSWORD"):
        MinioSettings.from_env({})


def test_minio_secret_is_hidden_in_repr() -> None:
    """The settings repr does not contain the secret key."""
    assert "minio-s3cret" not in repr(MinioSettings.from_env(MINIO_ENV))


def test_cdc_settings_log_in_as_lake_cdc() -> None:
    """The CDC role uses the server address of POSTGRES_* and its own LAKE_CDC_PASSWORD."""
    settings = PostgresSettings.cdc_from_env({**ENV, "POSTGRES_HOST": "postgres", "LAKE_CDC_PASSWORD": "cdc-s3cret"})
    assert (settings.host, settings.user, settings.password) == ("postgres", "lake_cdc", "cdc-s3cret")
    assert "cdc-s3cret" not in repr(settings)


def test_cdc_settings_need_their_password() -> None:
    """Without LAKE_CDC_PASSWORD the CDC role cannot log in: the variable is named."""
    with pytest.raises(MissingSettingError, match="LAKE_CDC_PASSWORD"):
        PostgresSettings.cdc_from_env(ENV)
