"""Connection settings read from the environment or .env; secrets never live in code (design 6.4)."""

from collections.abc import Mapping
from dataclasses import dataclass, field

from psycopg.conninfo import make_conninfo

NEWSROOM_DATABASE = "newsroom"
DATABASES = (NEWSROOM_DATABASE, "inference", "airflow", "mlflow")
BUCKETS = ("lake", "dvc", "mlflow", "media")

CDC_ROLE = "lake_cdc"
CDC_SLOT = "lake_cdc"
CDC_PUBLICATION = "newsroom_cdc"
CDC_TABLES = ("articles", "users", "sections")
CDC_USERS_COLUMNS = ("id", "name", "role", "created_at")


class MissingSettingError(RuntimeError):
    """Raised when a required environment variable is empty or absent."""


@dataclass(frozen=True)
class PostgresSettings:
    """Address and credentials of the PostgreSQL server; the password never appears in repr."""

    host: str
    port: int
    user: str
    password: str = field(repr=False)

    @classmethod
    def from_env(cls, env: Mapping[str, str]) -> "PostgresSettings":
        """Takes os.environ or any mapping and reads POSTGRES_HOST, _PORT, _USER, _PASSWORD.
        Host and port default to localhost:5432; raises MissingSettingError naming empty variables."""
        missing = [name for name in ("POSTGRES_USER", "POSTGRES_PASSWORD") if not env.get(name)]
        if missing:
            raise MissingSettingError(f"set {', '.join(missing)} in .env")
        return cls(
            host=env.get("POSTGRES_HOST") or "localhost",
            port=int(env.get("POSTGRES_PORT") or 5432),
            user=env["POSTGRES_USER"],
            password=env["POSTGRES_PASSWORD"],
        )

    @classmethod
    def cdc_from_env(cls, env: Mapping[str, str]) -> "PostgresSettings":
        """Returns the settings of the CDC role lake_cdc: host and port as from_env, password from
        LAKE_CDC_PASSWORD; raises MissingSettingError when it is empty."""
        if not env.get("LAKE_CDC_PASSWORD"):
            raise MissingSettingError("set LAKE_CDC_PASSWORD in .env")
        return cls(
            host=env.get("POSTGRES_HOST") or "localhost",
            port=int(env.get("POSTGRES_PORT") or 5432),
            user=CDC_ROLE,
            password=env["LAKE_CDC_PASSWORD"],
        )

    def conninfo(self, database: str) -> str:
        """Returns a libpq connection string for one database on this server, for psycopg.connect.
        It contains the password, so it is passed to the driver and never logged."""
        return make_conninfo(
            host=self.host, port=self.port, user=self.user, password=self.password, dbname=database
        )


@dataclass(frozen=True)
class MinioSettings:
    """Endpoint and root credentials of the MinIO object store (design 6.2); the secret never appears in repr."""

    endpoint: str
    access_key: str
    secret_key: str = field(repr=False)

    @classmethod
    def from_env(cls, env: Mapping[str, str]) -> "MinioSettings":
        """Takes os.environ or any mapping and reads MINIO_ENDPOINT, MINIO_ROOT_USER, MINIO_ROOT_PASSWORD.
        The endpoint defaults to http://localhost:9000; raises MissingSettingError naming empty variables."""
        missing = [name for name in ("MINIO_ROOT_USER", "MINIO_ROOT_PASSWORD") if not env.get(name)]
        if missing:
            raise MissingSettingError(f"set {', '.join(missing)} in .env")
        return cls(
            endpoint=env.get("MINIO_ENDPOINT") or "http://localhost:9000",
            access_key=env["MINIO_ROOT_USER"],
            secret_key=env["MINIO_ROOT_PASSWORD"],
        )
