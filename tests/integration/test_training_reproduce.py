"""Integration test of news.training.reproduce on real stores in a temporary directory (plan 8.6): MLflow
on SQLite, the dvc command with a local remote and a git repository for the code check. A toy run is
tracked, its snapshot is removed from the workspace and the cache, and the run is rebuilt from its
record; a wrong commit, other data or a score outside the tolerance are caught. No service is needed."""

import os
import shutil
import subprocess
import sys
from collections.abc import Iterator
from contextlib import contextmanager
from datetime import UTC, date, datetime
from pathlib import Path

import mlflow
import pandas as pd
import pytest
from mlflow import MlflowClient
from training_toy import CLASSES, rows

from news.training.registry import ModelRegistry, RegistrationError
from news.training.reproduce import Reproduction, ReproductionError
from news.training.run import TrainingRun
from news.training.snapshot import DvcCli, SnapshotDataset, TrainingSnapshot
from news.training.tracking import GitState, Lineage, MlflowTracker

AS_OF = datetime(2026, 9, 28, tzinfo=UTC)
GIT = ["git", "-c", "user.name=test", "-c", "user.email=test@example.invalid"]


def git(repo: Path, *args: str) -> str:
    """Runs git in repo and returns its output."""
    return subprocess.run([*GIT, "-C", str(repo), *args], capture_output=True, text=True, check=True).stdout.strip()


@pytest.fixture(scope="module")
def world(tmp_path_factory: pytest.TempPathFactory) -> Iterator[dict]:
    """A tracked toy run (keyword and tfidf) whose snapshot then leaves the workspace and the cache."""
    root = tmp_path_factory.mktemp("reproduce")
    code = root / "code"
    code.mkdir()
    git(code, "init", "-q")
    (code / "train.py").write_text("print('train')\n")
    git(code, "add", "train.py")
    git(code, "commit", "-q", "-m", "code")
    project = root / "project"
    project.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("AWS_", "MINIO_"))}
    for args in (["init", "--no-scm", "-q"], ["remote", "add", "-d", "local", str(root / "remote")]):
        subprocess.run([sys.executable, "-m", "dvc", *args], cwd=project, env=env, check=True, capture_output=True)
    snapshots = TrainingSnapshot(DvcCli(project, env))
    snapshot = snapshots.export(pd.DataFrame(rows(date(2026, 8, 25), 33, seed=1)), AS_OF)
    frame = snapshots.load(project / snapshot.dvc_file)
    report = TrainingRun(SnapshotDataset(frame, AS_OF), CLASSES).run(AS_OF)
    uri, before = f"sqlite:///{root / 'mlflow.db'}", mlflow.get_tracking_uri()
    tracker = MlflowTracker(uri, artifact_location=str(root / "artifacts"))
    lineage = Lineage.collect(GitState(git(code, "rev-parse", "HEAD"), False), snapshot.data_version,
                              project / snapshot.dvc_file, AS_OF)
    tracked = tracker.log(report, lineage, frame.head(3))
    (project / snapshot.path).unlink()
    (project / snapshot.dvc_file).unlink()
    shutil.rmtree(project / ".dvc" / "cache")
    client = MlflowClient(uri)
    yield {"client": client, "tracker": tracker, "tracked": tracked, "report": report, "code": code, "project": project,
           "reproduction": Reproduction(client, snapshots, CLASSES, repo=code), "snapshot": snapshot}
    mlflow.set_tracking_uri(before)


@contextmanager
def tagged(client: MlflowClient, run_id: str, key: str, value: str) -> Iterator[None]:
    """Sets a tag of the run for the duration of the block, then puts the old value back."""
    old = client.get_run(run_id).data.tags[key]
    client.set_tag(run_id, key, value)
    try:
        yield
    finally:
        client.set_tag(run_id, key, old)


def test_a_run_is_rebuilt_from_its_record(world: dict) -> None:
    """The pointer comes from MLflow, the snapshot from the DVC remote; macro-F1 and class_weight
    are exactly those of the run; the new run is tagged reproduces and is never registered."""
    run_id = world["tracked"].run_ids["tfidf"]
    comparison = world["reproduction"].run(run_id, world["tracker"])
    assert comparison.reproduced and comparison.warnings == []
    assert [name for name, _, _ in comparison.rows] == ["validation_macro_f1", "test_macro_f1"]
    assert all(new == old for _, old, new in comparison.rows)
    assert "class_weight" in [name for name, _, _ in comparison.params] and all(a == b for _, a, b in comparison.params)
    assert (world["project"] / world["snapshot"].path).exists()
    tags = world["client"].get_run(comparison.run_id).data.tags
    assert tags["reproduces"] == run_id and tags["reproduced"] == "true" and tags["data_version"] == world["snapshot"].data_version
    with pytest.raises(RegistrationError, match="reproduces run"):
        ModelRegistry(world["client"]).register(comparison.run_id)


def test_the_alias_resolves_to_the_run_of_its_version(world: dict) -> None:
    """news-section-classifier@<alias> -> the version -> the tfidf run it was registered from (on the toy
    set the rule is nearly perfect, so the alias is challenger; the lookup is the same for champion)."""
    run_id = world["tracked"].run_ids["tfidf"]
    alias = ModelRegistry(world["client"]).register(run_id).alias
    assert world["reproduction"].resolve(model=f"news-section-classifier@{alias}") == run_id
    with pytest.raises(ReproductionError, match="name@alias"):
        world["reproduction"].resolve(model="news-section-classifier")


def test_the_baseline_run_is_reproduced_too(world: dict) -> None:
    """The keyword run rebuilds with its own classifier only."""
    comparison = world["reproduction"].run(world["tracked"].run_ids["keyword"])
    assert comparison.reproduced and comparison.params == []


def test_an_unknown_commit_cannot_reproduce(world: dict) -> None:
    """A rewritten or unfetched commit is an error, before any data is pulled."""
    run_id = world["tracked"].run_ids["tfidf"]
    with tagged(world["client"], run_id, "git_commit", "0" * 40), pytest.raises(ReproductionError, match="not in this repository"):
        world["reproduction"].run(run_id)


def test_a_pointer_of_other_data_is_refused(world: dict) -> None:
    """The .dvc artifact must name the run's data_version."""
    run_id = world["tracked"].run_ids["tfidf"]
    with tagged(world["client"], run_id, "data_version", "f" * 32), pytest.raises(ReproductionError, match="pointer names md5"):
        world["reproduction"].run(run_id)


def test_a_score_outside_the_tolerance_is_not_reproduced(world: dict) -> None:
    """A recorded test macro-F1 0.05 away fails the check; the report says by how much."""
    run_id = world["tracked"].run_ids["tfidf"]
    recorded = world["client"].get_run(run_id).data.metrics["test_macro_f1"]
    world["client"].log_metric(run_id, "test_macro_f1", recorded - 0.05)
    try:
        comparison = world["reproduction"].run(run_id)
        assert not comparison.reproduced and "+0.0500" in comparison.report() and "NOT reproduced" in comparison.report()
    finally:
        world["client"].log_metric(run_id, "test_macro_f1", recorded)


def test_another_head_is_only_a_warning(world: dict) -> None:
    """A later commit reproduces the run but says which commit to check out (run last: it adds a commit)."""
    run_id = world["tracked"].run_ids["tfidf"]
    commit = world["client"].get_run(run_id).data.tags["git_commit"]
    (world["code"] / "later.py").write_text("print('later')\n")
    git(world["code"], "add", "later.py")
    git(world["code"], "commit", "-q", "-m", "later")
    comparison = world["reproduction"].run(run_id)
    assert comparison.reproduced and any(f"git checkout {commit[:8]}" in w for w in comparison.warnings)
