"""The Airflow stack of docker compose (lab-2 plan, step 5.1): every DAG imports and hello runs green.

Needs make up and AIRFLOW_ADMIN_PASSWORD; skips otherwise.
"""

import os
from urllib.error import URLError

import pytest

from news.airflow_client import AirflowClient, AirflowError

pytestmark = pytest.mark.integration


@pytest.fixture(scope="module")
def airflow() -> AirflowClient:
    """Returns a logged-in client of http://localhost:AIRFLOW_PORT; skips when Airflow is unset or down."""
    password = os.environ.get("AIRFLOW_ADMIN_PASSWORD", "")
    if not password:
        pytest.skip("AIRFLOW_ADMIN_PASSWORD is not set")
    client = AirflowClient(f"http://localhost:{os.environ.get('AIRFLOW_PORT', '8083')}")
    try:
        client.login(os.environ.get("AIRFLOW_ADMIN_USER", "admin"), password)
    except (URLError, ConnectionError) as error:
        pytest.skip(f"Airflow is not available ({type(error).__name__}); run make up")
    except AirflowError as error:
        pytest.fail(f"Airflow refused the login from .env: {error}")
    return client


def test_every_dag_file_imports(airflow: AirflowClient) -> None:
    """The dag-processor parsed dags/ without an import error."""
    assert airflow.import_errors() == 0


def test_hello_runs_green(airflow: AirflowClient) -> None:
    """A manual run of hello succeeds: scheduler, LocalExecutor and execution API work together."""
    airflow.unpause("hello")
    assert airflow.wait(airflow.trigger("hello")).state == "success"
