"""Reproduction of a tracked training run from its MLflow record (design 6.4 "Reproducibility"; plan 8.6).

Reproduction walks the lineage chain backwards and never touches the lakehouse:

1. the run: a nested model run by id, or a registered model by alias (news-section-classifier@champion
   -> its version -> the run it came from); its tags give git_commit, data_version and as_of;
2. the code: git_commit must exist in the repository (a rewritten or unfetched commit cannot rebuild
   anything: an error); HEAD at another commit or a changed working tree is a warning with the
   git checkout to run;
3. the data: the .dvc pointer logged on the parent run is downloaded; its md5 must be the run's
   data_version, then TrainingSnapshot.load pulls the snapshot by DVC and checks the file's md5;
4. the training: the same TrainingRun on the snapshot (same windows, TimeSplit.for_as_of; same seed),
   only the classifier of the run;
5. the comparison: validation and test macro-F1 and the chosen class_weight against the run; the
   run is reproduced when every |difference| is within the tolerance (0.01, README) and the
   parameters are equal. A new run is logged with the tag reproduces=<run_id>; ModelRegistry never
   registers such a run.

    python -m news.training.reproduce --run-id RUN_ID | --model news-section-classifier@champion
    (make reproduce RUN_ID=… | MODEL=…); exit 0 reproduced, 1 outside the tolerance, 2 cannot reproduce
"""

import argparse
import os
import subprocess
import sys
import tempfile
from collections.abc import Sequence
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path

from mlflow import MlflowClient

from news.training.run import RunReport, TrainingRun
from news.training.snapshot import SnapshotDataset, TrainingSnapshot, pointer_md5

REPO = Path(__file__).resolve().parents[3]
TOLERANCE = 0.01
COMPARED_METRICS = ("validation_macro_f1", "test_macro_f1")
COMPARED_PARAMS = ("class_weight", "C", "max_features", "seed")


class ReproductionError(RuntimeError):
    """The run cannot be reproduced: unknown commit, missing pointer, or data that is not the run's."""


@dataclass(frozen=True)
class Target:
    """What a run recorded: the classifier, its lineage tags, params and metrics."""

    run_id: str
    parent_run_id: str
    model: str
    git_commit: str
    data_version: str
    as_of: datetime
    params: dict[str, str]
    metrics: dict[str, float]


@dataclass
class Comparison:
    """The reproduced scores next to the recorded ones, the warnings and the new run id."""

    target: Target
    rows: list[tuple[str, float, float]]
    params: list[tuple[str, str, str]]
    tolerance: float
    warnings: list[str] = field(default_factory=list)
    run_id: str | None = None

    @property
    def reproduced(self) -> bool:
        """True when every metric is within the tolerance and every parameter is equal."""
        return all(abs(new - old) <= self.tolerance for _, old, new in self.rows) and all(a == b for _, a, b in self.params)

    def report(self) -> str:
        """Returns the comparison as text: one line per metric and parameter, then the verdict."""
        head = (f"run {self.target.run_id} ({self.target.model}), as_of {self.target.as_of.isoformat()}, "
                f"data_version {self.target.data_version}, git_commit {self.target.git_commit[:8]}")
        lines = [head]
        lines += [f"warning: {w}" for w in self.warnings]
        lines += [f"  {name:20} recorded {old:.4f}  reproduced {new:.4f}  diff {new - old:+.4f}" for name, old, new in self.rows]
        lines += [f"  {name:20} recorded {old}  reproduced {new}{'' if old == new else '  DIFFERENT'}" for name, old, new in self.params]
        verdict = "reproduced" if self.reproduced else "NOT reproduced"
        lines.append(f"{verdict} within ±{self.tolerance}" + (f"; logged as run {self.run_id}" if self.run_id else ""))
        return "\n".join(lines)


class Reproduction:
    """Rebuilds a tracked run from git_commit, the DVC snapshot and the same training (Template method)."""

    def __init__(self, client: MlflowClient, snapshots: TrainingSnapshot, classes: Sequence[str], repo: Path = REPO,
                 tolerance: float = TOLERANCE) -> None:
        """Takes the MLflow client, the snapshot store, the classes of the section map, the git
        repository the code is checked against and the tolerance on macro-F1."""
        self.client = client
        self.snapshots = snapshots
        self.classes = list(classes)
        self.repo = repo
        self.tolerance = tolerance

    def resolve(self, run_id: str | None = None, model: str | None = None) -> str:
        """Returns the run id: given, or the run of the version an alias (name@alias) points to."""
        if run_id:
            return run_id
        if not model or "@" not in model:
            raise ReproductionError("give a run id or a model as name@alias")
        name, alias = model.split("@", 1)
        return self.client.get_model_version_by_alias(name, alias).run_id

    def target(self, run_id: str) -> Target:
        """Reads what the run recorded; it must be a model run of a tracked training."""
        run = self.client.get_run(run_id)
        tags = run.data.tags
        missing = [k for k in ("model", "git_commit", "data_version", "as_of", "mlflow.parentRunId") if k not in tags]
        if missing:
            raise ReproductionError(f"run {run_id} is not a model run of a tracked training (no {missing})")
        return Target(run_id, tags["mlflow.parentRunId"], tags["model"], tags["git_commit"], tags["data_version"],
                      datetime.fromisoformat(tags["as_of"]), dict(run.data.params), dict(run.data.metrics))

    def check_code(self, target: Target) -> list[str]:
        """Returns warnings when the code is not exactly git_commit; raises when the commit is unknown."""
        if _git(self.repo, "rev-parse", "--git-dir") is None:
            env = os.environ.get("GIT_COMMIT", "")
            return [] if env == target.git_commit else [f"no git repository; this code is {env or 'unknown'}, the run used {target.git_commit}"]
        if _git(self.repo, "cat-file", "-e", f"{target.git_commit}^{{commit}}") is None:
            raise ReproductionError(f"commit {target.git_commit} is not in this repository (rewritten, or not fetched: git fetch)")
        warnings = []
        head = _git(self.repo, "rev-parse", "HEAD")
        if head != target.git_commit:
            warnings.append(f"HEAD is {head[:8]}, the run used {target.git_commit[:8]}: git checkout {target.git_commit[:8]} rebuilds its exact code")
        if _git(self.repo, "status", "--porcelain", "--untracked-files=all"):
            warnings.append("the working tree has changes or untracked files")
        return warnings

    def load_data(self, target: Target) -> tuple[object, Path]:
        """Downloads the .dvc pointer of the run, checks it names data_version, pulls and checks the
        snapshot; returns its rows and the pointer in the snapshot folder."""
        with tempfile.TemporaryDirectory() as folder:
            local = Path(self.client.download_artifacts(target.parent_run_id, "data", folder))
            pointers = sorted(local.glob("*.dvc"))
            if len(pointers) != 1:
                raise ReproductionError(f"run {target.parent_run_id} has {len(pointers)} .dvc pointers under data/")
            recorded = pointer_md5(pointers[0])
            if recorded != target.data_version:
                raise ReproductionError(f"the pointer names md5 {recorded}, the run's data_version is {target.data_version}")
            frame = self.snapshots.load(pointers[0])
            return frame, self.snapshots.dvc.project / self.snapshots.directory / pointers[0].name

    def retrain(self, target: Target, frame: object) -> RunReport:
        """Runs the same training on the snapshot: same as_of, windows and seed, the run's classifier only."""
        seed = int(target.params.get("seed", 0))
        return TrainingRun(SnapshotDataset(frame, target.as_of), self.classes, seed=seed).run(target.as_of, [target.model])

    def compare(self, target: Target, report: RunReport) -> Comparison:
        """Puts the reproduced metrics and parameters next to the recorded ones."""
        result = report.results[target.model]
        new = {**result.validation.metrics("validation_"), **result.test.metrics("test_")}
        rows = [(m, target.metrics[m], new[m]) for m in COMPARED_METRICS if m in target.metrics]
        params = [(p, target.params[p], str(result.params[p])) for p in COMPARED_PARAMS if p in target.params]
        return Comparison(target, rows, params, self.tolerance)

    def run(self, run_id: str, tracker: object | None = None) -> Comparison:
        """Reproduces the run; with a tracker (MlflowTracker) logs the new run tagged reproduces=run_id."""
        target = self.target(run_id)
        warnings = self.check_code(target)
        frame, dvc_file = self.load_data(target)
        report = self.retrain(target, frame)
        comparison = self.compare(target, report)
        comparison.warnings = warnings
        if tracker is not None:
            from news.training.tracking import GitState, Lineage

            lineage = Lineage.collect(GitState.read(self.repo), target.data_version, dvc_file, target.as_of)
            tracked = tracker.log(report, lineage, frame.head(5),
                                  extra_tags={"reproduces": run_id, "reproduced": str(comparison.reproduced).lower()})
            comparison.run_id = tracked.run_ids[target.model]
        return comparison


def _git(repo: Path, *args: str) -> str | None:
    """Returns the stripped output of a git command in repo, or None when it fails or git is missing."""
    try:
        result = subprocess.run(["git", *args], cwd=repo, capture_output=True, text=True, check=False)
    except FileNotFoundError:
        return None
    return result.stdout.strip() if result.returncode == 0 else None


def main(argv: Sequence[str] | None = None) -> int:
    """Reproduces a run or the run behind a model alias, prints the comparison; exit 0, 1 or 2."""
    from news.sections import SectionMap
    from news.training.snapshot import DvcCli, DvcError, SnapshotMismatchError
    from news.training.tracking import MlflowTracker

    parser = argparse.ArgumentParser(prog="python -m news.training.reproduce", description=__doc__.splitlines()[0])
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--run-id", help="the nested model run (e.g. tfidf) to reproduce")
    source.add_argument("--model", help="a registered model by alias, e.g. news-section-classifier@champion")
    parser.add_argument("--tolerance", type=float, default=TOLERANCE, help="allowed |difference| of macro-F1")
    parser.add_argument("--no-log", action="store_true", help="do not log the reproduction to MLflow")
    args = parser.parse_args(argv)
    uri = os.environ["MLFLOW_TRACKING_URI"]
    reproduction = Reproduction(MlflowClient(uri), TrainingSnapshot(DvcCli()), SectionMap.load().classes,
                                tolerance=args.tolerance)
    try:
        run_id = reproduction.resolve(args.run_id, args.model)
        comparison = reproduction.run(run_id, None if args.no_log else MlflowTracker(uri))
    except (ReproductionError, SnapshotMismatchError, DvcError) as error:
        print(f"cannot reproduce: {error}", file=sys.stderr)
        return 2
    print(comparison.report())
    return 0 if comparison.reproduced else 1


if __name__ == "__main__":
    sys.exit(main())
