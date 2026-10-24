"""Integration test of news.training.snapshot with the real dvc command on a temporary project and a
local remote (plan 8.2): export, lose data and cache, load back the same rows; a wrong pointer is
refused. No service is needed."""

import os
import shutil
import subprocess
import sys
from datetime import UTC, datetime
from pathlib import Path

import pandas as pd
import pytest

from news.training.snapshot import (
    DvcCli,
    DvcError,
    SnapshotMismatchError,
    TrainingSnapshot,
    file_md5,
)

AS_OF = datetime(2026, 10, 1, tzinfo=UTC)
ROWS = pd.DataFrame({"article_id": ["sport/1", "arts/2", "politics/3"], "label": ["sport", "arts", "politics"],
                     "event_timestamp": pd.to_datetime(["2026-09-01T09:00Z", "2026-09-02T10:30Z", "2026-09-03T11:00Z"]),
                     "author_articles_30d": [4.0, float("nan"), 1.0]})


@pytest.fixture
def snapshots(tmp_path: Path) -> TrainingSnapshot:
    """Returns TrainingSnapshot on a fresh DVC project (no git) whose default remote is a local folder."""
    project = tmp_path / "project"
    project.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("AWS_", "MINIO_"))}
    for args in (["init", "--no-scm", "-q"], ["remote", "add", "-d", "local", str(tmp_path / "remote")]):
        subprocess.run([sys.executable, "-m", "dvc", *args], cwd=project, env=env, check=True, capture_output=True)
    return TrainingSnapshot(DvcCli(project, env))


def test_export_then_load_from_the_remote_gives_the_same_rows(snapshots: TrainingSnapshot) -> None:
    """The md5 of the pointer is the file's md5; after deleting data and cache, load pulls it back."""
    snapshot = snapshots.export(ROWS, AS_OF)
    project = snapshots.dvc.project
    assert snapshot.dvc_file == Path("data/training/as_of=2026-10-01T00.parquet.dvc") and snapshot.rows == 3
    assert snapshot.data_version == file_md5(project / snapshot.path)
    (project / snapshot.path).unlink()
    shutil.rmtree(project / ".dvc" / "cache")
    pd.testing.assert_frame_equal(snapshots.load(project / snapshot.dvc_file), ROWS, check_dtype=False)


def test_a_second_export_of_the_same_rows_keeps_the_data_version(snapshots: TrainingSnapshot) -> None:
    """Rerunning the export of one as_of with the same rows gives the same md5."""
    assert snapshots.export(ROWS, AS_OF).data_version == snapshots.export(ROWS.copy(), AS_OF).data_version


def test_a_pointer_downloaded_elsewhere_is_placed_and_pulled(snapshots: TrainingSnapshot, tmp_path: Path) -> None:
    """A .dvc file from outside (as MLflow will hand it) is copied into data/training and pulled."""
    snapshot = snapshots.export(ROWS, AS_OF)
    project = snapshots.dvc.project
    outside = tmp_path / "artifact" / snapshot.dvc_file.name
    outside.parent.mkdir()
    shutil.copyfile(project / snapshot.dvc_file, outside)
    shutil.rmtree(project / "data")
    assert len(snapshots.load(outside)) == 3


def test_a_present_file_is_read_without_the_remote(snapshots: TrainingSnapshot, tmp_path: Path) -> None:
    """The workspace already holds the exported rows: load needs no remote (it is removed here)."""
    snapshot = snapshots.export(ROWS, AS_OF)
    shutil.rmtree(tmp_path / "remote")
    assert len(snapshots.load(snapshots.dvc.project / snapshot.dvc_file)) == 3


def test_a_file_that_does_not_match_its_pointer_is_refused(snapshots: TrainingSnapshot) -> None:
    """Data changed after the export: load raises instead of training on other rows."""
    snapshot = snapshots.export(ROWS, AS_OF, push=False)
    project = snapshots.dvc.project
    (project / snapshot.path).write_bytes(b"not the snapshot")
    with pytest.raises((SnapshotMismatchError, DvcError)):
        snapshots.load(project / snapshot.dvc_file)
