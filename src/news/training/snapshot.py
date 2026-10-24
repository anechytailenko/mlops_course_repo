"""The DVC snapshot of training_dataset, the data version of a training run (design 5.2 "Versioning",
6.1 "Version point"; plan 8.2).

A training run reads training_dataset at as_of (Feast point-in-time join over the lakehouse). To
rebuild the run later without the lakehouse, the exact rows it read are exported once:

* TrainingSnapshot.export writes data/training/as_of=<YYYY-MM-DDTHH>.parquet (rows in the order of
  training_dataset, no pandas index and no library metadata, so the same rows always give the same
  bytes), runs dvc add and dvc push to the remote of .dvc/config (s3://dvc/newsroom on MinIO) and
  returns a Snapshot: the md5 DVC computed is the data_version, the .dvc file the pointer that
  train_classifier logs to MLflow (plan 8.3).
* TrainingSnapshot.load takes such a .dvc file (from the workspace or downloaded from a run), puts it
  next to where its data belongs, runs dvc pull, checks the md5 of the file against the pointer and
  reads the rows. SnapshotDataset hands them to TrainingRun through the same build(as_of) as
  TrainingDatasetBuilder, so a run trains from the snapshot exactly as from the lakehouse.

DvcCli is the adapter around the dvc command (credentials from MINIO_ROOT_* at run time, never
stored); a test passes one on a temporary project with a local remote.

    python -m news.training.snapshot export [--as-of 2026-10-01] [--no-push] [--json]   (make snapshot AS_OF=…)
    python -m news.training.snapshot pull data/training/as_of=2026-10-01T00.parquet.dvc
"""

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path

import pandas as pd
import pyarrow as pa
import pyarrow.parquet as pq
import yaml

REPO = Path(__file__).resolve().parents[3]
SNAPSHOT_DIR = Path("data") / "training"


class DvcError(RuntimeError):
    """A dvc command failed; the message ends with dvc's own error line."""


class SnapshotMismatchError(ValueError):
    """The pulled file does not have the md5 its .dvc pointer names."""


@dataclass(frozen=True)
class Snapshot:
    """One exported training_dataset: its as_of, rows, data file, .dvc pointer and data_version (md5)."""

    as_of: datetime
    rows: int
    path: Path
    dvc_file: Path
    data_version: str


class DvcCli:
    """Adapter around the dvc command in one DVC project (the repository by default)."""

    def __init__(self, project: Path = REPO, env: Mapping[str, str] | None = None) -> None:
        """Takes the project root and the environment of the dvc process; MINIO_ROOT_USER and
        MINIO_ROOT_PASSWORD become the AWS_* variables the S3 remote reads."""
        base = dict(os.environ if env is None else env)
        if base.get("MINIO_ROOT_USER"):
            base.setdefault("AWS_ACCESS_KEY_ID", base["MINIO_ROOT_USER"])
            base.setdefault("AWS_SECRET_ACCESS_KEY", base.get("MINIO_ROOT_PASSWORD", ""))
        self.project = project
        self.env = base

    def run(self, *args: str) -> None:
        """Runs dvc with args in the project; raises DvcError with dvc's message on failure."""
        result = subprocess.run([sys.executable, "-m", "dvc", *args], cwd=self.project, env=self.env,
                                capture_output=True, text=True, check=False)
        if result.returncode != 0:
            lines = (result.stderr or result.stdout).strip().splitlines()
            raise DvcError(f"dvc {' '.join(args)} failed: {lines[-1] if lines else result.returncode}")

    def add(self, path: Path) -> Path:
        """Tracks the file at path (relative to the project) and returns its .dvc pointer."""
        self.run("add", "-q", str(path))
        return path.with_name(path.name + ".dvc")

    def push(self, dvc_file: Path) -> None:
        """Uploads the data of one pointer to the default remote."""
        self.run("push", "-q", str(dvc_file))

    def pull(self, dvc_file: Path) -> None:
        """Downloads the data of one pointer from the default remote into the workspace."""
        self.run("pull", "-q", str(dvc_file))


class TrainingSnapshot:
    """Exports training_dataset to DVC and loads it back (Adapter/repository over data/training)."""

    def __init__(self, dvc: DvcCli, directory: Path = SNAPSHOT_DIR) -> None:
        """Takes the DVC adapter and the folder of the snapshots, relative to its project."""
        self.dvc = dvc
        self.directory = directory

    def relative_path(self, as_of: datetime) -> Path:
        """Returns the data file of as_of relative to the project: as_of=YYYY-MM-DDTHH.parquet."""
        return self.directory / f"as_of={as_of.astimezone(UTC):%Y-%m-%dT%H}.parquet"

    @staticmethod
    def as_of(dvc_file: Path) -> datetime:
        """Returns the as_of a snapshot pointer names: as_of=YYYY-MM-DDTHH.parquet.dvc -> that hour, UTC."""
        found = re.fullmatch(r"as_of=(\d{4}-\d{2}-\d{2}T\d{2})\.parquet\.dvc", dvc_file.name)
        if found is None:
            raise ValueError(f"{dvc_file.name} is not a snapshot pointer as_of=YYYY-MM-DDTHH.parquet.dvc")
        return datetime.strptime(found.group(1), "%Y-%m-%dT%H").replace(tzinfo=UTC)

    def export(self, frame: pd.DataFrame, as_of: datetime, push: bool = True) -> Snapshot:
        """Writes the rows, dvc add (and dvc push unless push is False); returns the Snapshot."""
        relative = self.relative_path(as_of)
        target = self.dvc.project / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        write_parquet(frame, target)
        dvc_file = self.dvc.add(relative)
        if push:
            self.dvc.push(dvc_file)
        return Snapshot(as_of, len(frame), relative, dvc_file, pointer_md5(self.dvc.project / dvc_file))

    def load(self, dvc_file: Path) -> pd.DataFrame:
        """Takes a .dvc pointer of a snapshot (anywhere on disk), copies it into the snapshot folder
        if needed, pulls its data unless the workspace already holds it and returns the rows.
        Raises SnapshotMismatchError when the file's md5 differs from the pointer."""
        local = self.dvc.project / self.directory / dvc_file.name
        if dvc_file.resolve() != local.resolve():
            local.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(dvc_file, local)
        data = local.with_name(local.name.removesuffix(".dvc"))
        expected = pointer_md5(local)
        if not data.exists() or file_md5(data) != expected:
            self.dvc.pull(local.relative_to(self.dvc.project))
        actual = file_md5(data)
        if actual != expected:
            raise SnapshotMismatchError(f"{data.name}: md5 {actual} but the pointer names {expected}")
        return pd.read_parquet(data)


class SnapshotDataset:
    """training_dataset read from a snapshot, with the interface of TrainingDatasetBuilder."""

    def __init__(self, frame: pd.DataFrame, as_of: datetime) -> None:
        """Takes the rows of the snapshot and the as_of they were exported for."""
        self.frame = frame
        self.as_of = as_of

    def loaded_until(self) -> datetime:
        """Returns the as_of of the snapshot (nothing later was exported)."""
        return self.as_of

    def build(self, as_of: datetime) -> pd.DataFrame:
        """Returns the rows; a snapshot answers only for its own as_of."""
        if as_of != self.as_of:
            raise ValueError(f"the snapshot is for as_of {self.as_of}, not {as_of}")
        return self.frame.copy()


def write_parquet(frame: pd.DataFrame, path: Path) -> None:
    """Writes frame without index and schema metadata (no pandas or library versions in the
    footer's key-value part), so the same rows give the same bytes."""
    table = pa.Table.from_pandas(frame, preserve_index=False).replace_schema_metadata(None)
    pq.write_table(table, path, compression="zstd")


def pointer_md5(dvc_file: Path) -> str:
    """Returns the md5 a single-file .dvc pointer records: the data_version."""
    (out,) = yaml.safe_load(dvc_file.read_text())["outs"]
    return out["md5"]


def file_md5(path: Path) -> str:
    """Returns the md5 of a file's bytes, as DVC computes it for a single file."""
    digest = hashlib.md5(usedforsecurity=False)
    with path.open("rb") as handle:
        for block in iter(lambda: handle.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def main(argv: Sequence[str] | None = None) -> int:
    """export: builds training_dataset from the lakehouse and snapshots it; pull: loads a pointer."""
    from news.features.entity_df import utc_time

    parser = argparse.ArgumentParser(prog="python -m news.training.snapshot", description=__doc__.splitlines()[0])
    commands = parser.add_subparsers(dest="command", required=True)
    export = commands.add_parser("export", help="snapshot training_dataset at as_of")
    export.add_argument("--as-of", type=utc_time, default=None, help="training time (default: end of the last loaded hour)")
    export.add_argument("--no-push", action="store_true", help="dvc add only")
    export.add_argument("--json", action="store_true", help="end with one JSON line: as_of, rows, dvc_file, data_version")
    pull = commands.add_parser("pull", help="pull the data of a .dvc pointer and check its md5")
    pull.add_argument("dvc_file", type=Path)
    args = parser.parse_args(argv)
    snapshots = TrainingSnapshot(DvcCli())
    if args.command == "pull":
        frame = snapshots.load(args.dvc_file)
        print(f"{args.dvc_file.name}: {len(frame)} rows, md5 {pointer_md5(args.dvc_file)} checked")
        return 0
    from news.cdc.raw import RawChangeWriter
    from news.clean import CleanArticlesTable
    from news.feature_store import LakehouseFeatureStore
    from news.features.training_dataset import TrainingDatasetBuilder
    from news.lake import S3Store

    builder = TrainingDatasetBuilder(RawChangeWriter(S3Store.from_env(os.environ)), CleanArticlesTable.from_env(os.environ),
                                     LakehouseFeatureStore.from_env(os.environ).open())
    as_of = args.as_of or builder.loaded_until()
    snapshot = snapshots.export(builder.build(as_of), as_of, push=not args.no_push)
    print(f"as_of {as_of.isoformat()}: {snapshot.rows} rows -> {snapshot.path}\n"
          f"data_version (md5) {snapshot.data_version}, pointer {snapshot.dvc_file}"
          f"{'' if args.no_push else ', pushed'}")
    if args.json:
        print(json.dumps({"as_of": as_of.isoformat(), "rows": snapshot.rows, "dvc_file": str(snapshot.dvc_file),
                          "data_version": snapshot.data_version}))
    return 0


if __name__ == "__main__":
    sys.exit(main())
