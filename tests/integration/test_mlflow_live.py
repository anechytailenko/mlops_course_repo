"""Integration tests of the MLflow server of docker compose (design 6.2; plan 8.1): a run logged
from the laptop lands in the PostgreSQL database mlflow, its artifact in the bucket mlflow, and
both read back through the server. Skipped while the server is down (make up)."""

import os
import urllib.request
import uuid
from collections.abc import Iterator
from pathlib import Path

import psycopg
import pytest

from news.config import PostgresSettings

pytestmark = pytest.mark.integration

TRACKING_URI = os.environ.get("MLFLOW_TRACKING_URI", "http://localhost:5050")


@pytest.fixture(scope="module")
def client() -> object:
    """Returns an MlflowClient on the server; skips when it does not answer /health."""
    try:
        urllib.request.urlopen(f"{TRACKING_URI}/health", timeout=3).close()
    except OSError as error:
        pytest.skip(f"MLflow is not available ({type(error).__name__}); run make up")
    from mlflow import MlflowClient

    return MlflowClient(tracking_uri=TRACKING_URI)


@pytest.fixture
def run(client: object, tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Iterator[object]:
    """Logs a run with a param, a metric and one text artifact in a throwaway experiment, from an
    empty working directory; deletes the experiment afterwards."""
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("MLFLOW_ENABLE_PROXY_MULTIPART_DOWNLOAD", "false")
    experiment = client.create_experiment(f"integration-{uuid.uuid4().hex[:8]}")
    created = client.create_run(experiment)
    client.log_param(created.info.run_id, "seed", "0")
    client.log_metric(created.info.run_id, "test_macro_f1", 0.793)
    (tmp_path / "report.txt").write_text("macro-F1 0.793\n")
    client.log_artifact(created.info.run_id, str(tmp_path / "report.txt"))
    client.set_terminated(created.info.run_id)
    yield client.get_run(created.info.run_id)
    client.delete_experiment(experiment)


def test_the_run_reads_back_through_the_server(client: object, run: object, tmp_path: Path) -> None:
    """Param, metric and artifact come back; the artifact URI is served by MLflow, not a local path."""
    assert run.data.params == {"seed": "0"} and run.data.metrics == {"test_macro_f1": 0.793}
    assert run.info.artifact_uri.startswith("mlflow-artifacts:/")
    downloaded = client.download_artifacts(run.info.run_id, "report.txt", str(tmp_path / "down"))
    assert Path(downloaded).read_text() == "macro-F1 0.793\n"
    assert not (tmp_path / "mlruns").exists() and not (tmp_path / "mlartifacts").exists()


def test_the_run_is_stored_in_postgres(run: object, postgres: PostgresSettings) -> None:
    """The backend store is the database mlflow: the run is a row of its table runs."""
    with psycopg.connect(postgres.conninfo("mlflow")) as connection:
        row = connection.execute("SELECT status FROM runs WHERE run_uuid = %s", (run.info.run_id,)).fetchone()
    assert row == ("FINISHED",)


def test_the_artifact_is_in_the_bucket_mlflow(run: object, s3: object) -> None:
    """The artifact store is the MinIO bucket mlflow: report.txt lies under the run's id."""
    keys = [o["Key"] for o in s3.list_objects_v2(Bucket="mlflow").get("Contents", [])]
    assert any(run.info.run_id in k and k.endswith("report.txt") for k in keys)
