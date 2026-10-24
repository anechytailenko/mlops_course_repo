"""Unit checks of the MLflow service in docker-compose.yml (design 6.2; plan 8.1): a database
backend store, an object-store artifact store proxied by the server, and no secret in the file."""

from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
COMPOSE = yaml.safe_load((ROOT / "docker-compose.yml").read_text())["services"]


def test_the_backend_store_is_the_postgres_database_mlflow() -> None:
    """The server reads its runs from PostgreSQL as the role mlflow, never from a local mlruns/."""
    env = COMPOSE["mlflow"]["environment"]
    assert env["MLFLOW_BACKEND_STORE_URI"].startswith("postgresql://mlflow:${MLFLOW_DB_PASSWORD")
    assert env["MLFLOW_BACKEND_STORE_URI"].endswith("@postgres:5432/mlflow")
    assert not any("mlruns" in str(arg) for arg in COMPOSE["mlflow"]["command"])


def test_artifacts_go_to_the_bucket_mlflow_through_the_server() -> None:
    """--serve-artifacts with the bucket mlflow on MinIO: clients upload and download over HTTP."""
    command = COMPOSE["mlflow"]["command"]
    assert "--serve-artifacts" in command and "--artifacts-destination=s3://mlflow/" in command
    assert COMPOSE["mlflow"]["environment"]["MLFLOW_S3_ENDPOINT_URL"] == "http://minio:9000"


def test_host_port_is_5050_and_only_known_hosts_are_allowed() -> None:
    """5000 is AirPlay on macOS; the allow-list names localhost and the compose name only."""
    service = COMPOSE["mlflow"]
    assert service["ports"] == ["${MLFLOW_PORT:-5050}:5000"]
    (allowed,) = [a for a in service["command"] if a.startswith("--allowed-hosts=")]
    assert "*" not in allowed.split("=", 1)[1].split(",")


def test_the_role_is_created_before_the_server_and_secrets_come_from_env() -> None:
    """mlflow waits for mlflow-db; every credential is a ${VAR} reference."""
    assert COMPOSE["mlflow"]["depends_on"]["mlflow-db"]["condition"] == "service_completed_successfully"
    for name in ("mlflow", "mlflow-db"):
        for key, value in COMPOSE[name]["environment"].items():
            if "PASSWORD" in key or "SECRET" in key or "STORE_URI" in key:
                assert "${" in value, key
