"""Integration test of news.training.registry on a real MLflow store (SQLite and an artifact folder
in a temporary directory, no server): versions, their lineage tags and the champion rule (plan 8.4)."""

from pathlib import Path

import mlflow
import pandas as pd
import pytest
from mlflow import MlflowClient

from news.training.registry import (
    CHALLENGER,
    CHAMPION,
    MODEL_NAME,
    ModelRegistry,
    RegistrationError,
)


class ConstantModel(mlflow.pyfunc.PythonModel):
    """A pyfunc that answers sport for every row: enough to register and load."""

    def predict(self, context: object, model_input: pd.DataFrame, params: dict | None = None) -> list[str]:
        """Returns sport per row."""
        return ["sport"] * len(model_input)


@pytest.fixture
def client(tmp_path: Path) -> MlflowClient:
    """An MlflowClient on a fresh SQLite store; restores the tracking URI afterwards."""
    before, uri = mlflow.get_tracking_uri(), f"sqlite:///{tmp_path / 'mlflow.db'}"
    mlflow.set_tracking_uri(uri)
    mlflow.set_experiment(experiment_id=mlflow.create_experiment("x", artifact_location=str(tmp_path / "artifacts")))
    yield MlflowClient(uri)
    mlflow.set_tracking_uri(before)


def tracked(gain: float = 0.2, dirty: str = "false", role: str = "candidate") -> str:
    """Logs a run like a nested run of MlflowTracker (tags, metrics, a pyfunc); returns its id."""
    tags = {"role": role, "git_commit": "abc1234", "git_dirty": dirty, "data_version": "74bd8966", "as_of": "2026-10-01T00:00:00+00:00",
            "feature_service": "section_classifier_v1"}
    with mlflow.start_run(tags=tags) as run:
        mlflow.log_metrics({"test_macro_f1": 0.6 + gain, "baseline_test_macro_f1": 0.6, "gain_over_baseline": gain})
        mlflow.pyfunc.log_model(name="model", python_model=ConstantModel(), pip_requirements=["mlflow"])
    return run.info.run_id


def test_the_first_clean_model_over_the_bar_is_champion_the_next_challenger(client: MlflowClient) -> None:
    """v1 → @champion; v2 → @challenger, the champion stays on v1."""
    registry = ModelRegistry(client)
    first, second = registry.register(tracked(0.2)), registry.register(tracked(0.3))
    assert (first.version, first.alias, second.version, second.alias) == ("1", CHAMPION, "2", CHALLENGER)
    assert str(client.get_model_version_by_alias(MODEL_NAME, CHAMPION).version) == "1"
    assert "human decision" in second.reason


def test_the_version_carries_the_lineage_of_its_run(client: MlflowClient) -> None:
    """run_id, git_commit, data_version, as_of and the test scores are tags of the version."""
    run_id = tracked(0.205)
    version = client.get_model_version(MODEL_NAME, ModelRegistry(client).register(run_id).version)
    assert version.run_id == run_id and version.tags["run_id"] == run_id
    assert version.tags["git_commit"] == "abc1234" and version.tags["data_version"] == "74bd8966"
    assert version.tags["as_of"].startswith("2026-10-01") and version.tags["gain_over_baseline"] == "0.2050"


def test_registering_a_run_again_changes_nothing(client: MlflowClient) -> None:
    """The second call returns the same version and alias; no second version appears."""
    registry, run_id = ModelRegistry(client), tracked()
    first, again = registry.register(run_id), registry.register(run_id)
    assert (again.version, again.alias, again.new) == (first.version, CHAMPION, False)
    assert len(client.search_model_versions(f"name = '{MODEL_NAME}'")) == 1


@pytest.mark.parametrize(("gain", "dirty", "why"), [(0.05, "false", "gain over the baseline"),
                                                     (0.2, "true", "git_dirty is true"),
                                                     (0.2, "unknown", "git_dirty is unknown")])
def test_below_the_bar_or_not_rebuildable_is_never_champion(client: MlflowClient, gain: float, dirty: str, why: str) -> None:
    """A gain under 0.10 or a run not from a clean commit becomes @challenger, with no champion."""
    registry = ModelRegistry(client)
    registration = registry.register(tracked(gain, dirty))
    assert registration.alias == CHALLENGER and why in registration.reason and registry.champion() is None


def test_the_baseline_run_is_not_registered(client: MlflowClient) -> None:
    """Only the run of a trained model (role candidate) becomes a version."""
    with pytest.raises(RegistrationError, match="not a trained model's run"):
        ModelRegistry(client).register(tracked(role="baseline"))


def test_the_champion_loads_by_alias(client: MlflowClient) -> None:
    """models:/news-section-classifier@champion loads as pyfunc and answers."""
    ModelRegistry(client).register(tracked())
    model = mlflow.pyfunc.load_model(f"models:/{MODEL_NAME}@{CHAMPION}")
    assert list(model.predict(pd.DataFrame({"headline": ["x", "y"]}))) == ["sport", "sport"]
