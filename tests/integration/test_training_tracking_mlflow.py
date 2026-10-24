"""Integration test of news.training.tracking on a real MLflow store: a SQLite database and an
artifact folder in a temporary directory, no server (the server is checked in test_mlflow_live).
One toy training is logged and read back: runs, tags, metrics, artifacts and the model (plan 8.3)."""

from datetime import UTC, datetime
from pathlib import Path

import mlflow
import numpy as np
import pytest
from mlflow import MlflowClient
from training_toy import CLASSES, SPLIT, dataset

from news.features.article_features import features_frame
from news.sections import SectionMap
from news.training.model import requests_from_examples
from news.training.run import TrainingRun
from news.training.tracking import (
    EXPERIMENT,
    GitState,
    Lineage,
    MlflowTracker,
    TrackedRun,
)

POINTER = "outs:\n- md5: 0123456789abcdef0123456789abcdef\n  size: 1\n  hash: md5\n  path: as_of=2026-09-28T00.parquet\n"


@pytest.fixture(scope="module")
def logged(tmp_path_factory: pytest.TempPathFactory) -> tuple:
    """Trains both classifiers on the toy set and logs them; restores the tracking URI afterwards."""
    root = tmp_path_factory.mktemp("mlflow")
    dvc_file = root / "as_of=2026-09-28T00.parquet.dvc"
    dvc_file.write_text(POINTER)
    data = dataset()
    report = TrainingRun(data, CLASSES).run(split=SPLIT)
    lineage = Lineage.collect(GitState("abc1234", False), "0123456789abcdef0123456789abcdef", dvc_file,
                              datetime(2026, 9, 28, tzinfo=UTC), SectionMap.load())
    uri, before = f"sqlite:///{root / 'mlflow.db'}", mlflow.get_tracking_uri()
    tracked = MlflowTracker(uri, artifact_location=str(root / "artifacts")).log(report, lineage, data.frame.head(3))
    yield MlflowClient(uri), tracked, report, data.frame
    mlflow.set_tracking_uri(before)


def test_one_parent_and_a_nested_run_per_classifier(logged: tuple) -> None:
    """The parent of the experiment holds two nested runs, keyword (baseline) and tfidf (candidate)."""
    client, tracked, _, _ = logged
    experiment = client.get_experiment_by_name(EXPERIMENT)
    runs = {r.info.run_id: r for r in client.search_runs([experiment.experiment_id])}
    assert set(runs) == {tracked.parent_run_id, *tracked.run_ids.values()}
    for name, run_id in tracked.run_ids.items():
        tags = runs[run_id].data.tags
        assert tags["mlflow.parentRunId"] == tracked.parent_run_id and tags["model"] == name
        assert tags["role"] == ("baseline" if name == "keyword" else "candidate")


def test_every_run_carries_the_lineage_tags(logged: tuple) -> None:
    """git_commit, data_version, as_of, feature and map versions and the split are on all three runs."""
    client, tracked, _, _ = logged
    for run_id in [tracked.parent_run_id, *tracked.run_ids.values()]:
        tags = client.get_run(run_id).data.tags
        assert tags["git_commit"] == "abc1234" and tags["git_dirty"] == "false"
        assert tags["data_version"] == "0123456789abcdef0123456789abcdef" and tags["as_of"].startswith("2026-09-28")
        assert tags["feature_service"] == "section_classifier_v1" and '"test": "2026-09-24' in tags["split"]


def test_the_metrics_and_params_are_those_of_the_report(logged: tuple) -> None:
    """Validation and test metrics equal the Evaluation; the model also has its gain over the baseline."""
    client, tracked, report, _ = logged
    keyword = client.get_run(tracked.run_ids["keyword"]).data
    tfidf = client.get_run(tracked.run_ids["tfidf"]).data
    assert tfidf.metrics["test_macro_f1"] == pytest.approx(report.results["tfidf"].test.macro_f1)
    assert tfidf.metrics["gain_over_baseline"] == pytest.approx(
        report.results["tfidf"].test.macro_f1 - report.results["keyword"].test.macro_f1)
    assert "gain_over_baseline" not in keyword.metrics and "validation_top3" in keyword.metrics
    assert tfidf.params["class_weight"] in {"None", "balanced"} and "validation_macro_f1_by_class_weight" in tfidf.params
    assert client.get_run(tracked.parent_run_id).data.params["train_examples"] == "50"


def test_the_artifacts_hold_the_pointer_report_defaults_and_confusion(logged: tuple) -> None:
    """Parent: the .dvc pointer, the report, the defaults; nested: the confusion matrices as CSV and PNG."""
    client, tracked, _, _ = logged
    parent = {a.path for a in client.list_artifacts(tracked.parent_run_id)}
    assert {"data", "report.txt", "author_defaults.json"} <= parent
    assert [a.path for a in client.list_artifacts(tracked.parent_run_id, "data")] == ["data/as_of=2026-09-28T00.parquet.dvc"]
    nested = {a.path for a in client.list_artifacts(tracked.run_ids["tfidf"])}
    assert {"confusion_test.csv", "confusion_test.png", "confusion_validation.png", "report.txt"} <= nested


def test_the_loaded_model_answers_like_the_trained_one(logged: tuple) -> None:
    """models:/… loads as pyfunc and gives the probabilities and answers of the fitted classifier."""
    _, tracked, report, frame = logged
    test = SPLIT.apply(frame).test
    requests = requests_from_examples(test, CLASSES)
    for name in ("keyword", "tfidf"):
        loaded = mlflow.pyfunc.load_model(tracked.model_uris[name])
        original = report.results[name].model
        expected = original.predict_proba(features_frame(test, report.defaults))
        np.testing.assert_allclose(loaded.unwrap_python_model().predict_proba(requests), expected)
        assert list(loaded.predict(requests).top_section) == list(original.predict(features_frame(test, report.defaults)))


def test_nothing_is_written_to_mlruns(logged: tuple) -> None:
    """The store is the database and the artifact folder given; no mlruns/ appears in the working dir."""
    assert isinstance(logged[1], TrackedRun) and not Path("mlruns").exists()
