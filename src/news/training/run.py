"""One training run of the section classifiers (design 5.4, 6.1 train_classifier; plans 7.4, 8.3).

TrainingRun has a fixed order (Template method), the same for every classifier:

1. training_dataset at as_of (news.features.training_dataset, Feast point-in-time join);
2. the time split of as_of (TimeSplit.for_as_of: model v1 at 2026-10-01, otherwise retraining);
3. AuthorDefaults fitted on the train labels only, then article_features() of every row;
4. fit on train: the keyword baseline learns its prior, the trained model also chooses
   class_weight on validation (tune);
5. evaluate on validation and on test (news.training.evaluate).

The classifier is chosen by name (make_classifier), so one run fits the baseline and the model on
the same examples. RunReport compares them on test against the targets of design 2: macro-F1 ≥ 0.80
and ≥ the keyword baseline + 0.10.

The command trains from the lakehouse, or from a DVC snapshot (--snapshot). With --track it first
exports the snapshot of as_of (news.training.snapshot), trains from the file it wrote and logs
the run to MLflow (news.training.tracking) with git_commit and data_version; the commit comes
from git, or from --git-commit / GIT_COMMIT.

    python -m news.training.run [--as-of 2026-10-01] [--model keyword|tfidf|both]   (make train)
    python -m news.training.run --track [--as-of …] [--snapshot DVC_FILE] [--git-commit SHA] [--json]   (make train TRACK=1)
"""

import argparse
import json
import os
import sys
from collections.abc import Sequence
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path

import pandas as pd

from news.features.article_features import AuthorDefaults, features_frame
from news.features.entity_df import utc_time
from news.training.classifiers import CLASSIFIERS, make_classifier
from news.training.evaluate import Evaluation, evaluate
from news.training.split import TimeSplit
from news.training.tfidf import tune

BASELINE = "keyword"
TARGET_MACRO_F1 = 0.80
TARGET_OVER_BASELINE = 0.10


@dataclass(frozen=True)
class ModelResult:
    """One fitted classifier, its parameters and its scores on validation and test."""

    name: str
    model: object
    params: dict
    validation: Evaluation
    test: Evaluation


@dataclass(frozen=True)
class RunReport:
    """Everything one run produced: as_of, the split, the defaults and one result per classifier."""

    as_of: datetime
    split: TimeSplit
    sizes: dict[str, int]
    defaults: AuthorDefaults
    results: dict[str, ModelResult] = field(default_factory=dict)

    def comparison(self) -> list[str]:
        """Returns one line per trained model: its test macro-F1 against the two targets of design 2."""
        if BASELINE not in self.results:
            return []
        baseline = self.results[BASELINE].test.macro_f1
        lines = []
        for name, result in self.results.items():
            if name == BASELINE:
                continue
            score, gain = result.test.macro_f1, result.test.macro_f1 - baseline
            lines.append(f"{name}: test macro-F1 {score:.3f} ({'≥' if score >= TARGET_MACRO_F1 else '<'} "
                         f"{TARGET_MACRO_F1}), {gain:+.3f} over {BASELINE} "
                         f"({'≥' if gain >= TARGET_OVER_BASELINE else '<'} +{TARGET_OVER_BASELINE})")
        return lines

    def report(self) -> str:
        """Returns the run as text: windows, sizes, then validation and test of every classifier."""
        windows = ", ".join(f"{part} {span} ({self.sizes[part]})" for part, span in self.split.describe().items())
        parts = [f"as_of {self.as_of.isoformat()}  split: {windows}"]
        for name, result in self.results.items():
            params = ", ".join(f"{k}={v}" for k, v in result.params.items())
            parts += [f"\n=== {name} {params}", result.validation.report("validation"), result.test.report("test")]
        comparison = self.comparison()
        if comparison:
            parts += ["\n=== comparison (design 2)", *comparison]
        return "\n".join(parts)


class TrainingRun:
    """Template method: training_dataset -> split -> features -> fit -> evaluate, per classifier."""

    def __init__(self, dataset: object, classes: Sequence[str], seed: int = 0) -> None:
        """Takes the training_dataset builder (build(as_of), loaded_until()), the classes in the
        order of the section map and the seed of the trained model."""
        self.dataset = dataset
        self.classes = list(classes)
        self.seed = seed

    def run(self, as_of: datetime | None = None, models: Sequence[str] = CLASSIFIERS,
            split: TimeSplit | None = None) -> RunReport:
        """Fits and evaluates every classifier of models at as_of (default: the end of the last loaded
        hour) on the split (default: TimeSplit.for_as_of). An empty part is an error."""
        as_of = as_of or self.dataset.loaded_until()
        split = split or TimeSplit.for_as_of(as_of)
        parts = split.apply(self.dataset.build(as_of))
        empty = [name for name, size in parts.sizes().items() if size == 0]
        if empty:
            raise ValueError(f"no examples in {empty} for as_of {as_of} and split {split.describe()}")
        defaults = AuthorDefaults.from_labels(parts.train.label, self.classes)
        train, validation, test = (features_frame(p, defaults) for p in (parts.train, parts.validation, parts.test))
        report = RunReport(as_of, split, parts.sizes(), defaults)
        for name in models:
            model, params = self.fit(name, train, list(parts.train.label), validation, list(parts.validation.label))
            report.results[name] = ModelResult(name, model, params, self.score(model, validation, parts.validation.label),
                                               self.score(model, test, parts.test.label))
        return report

    def fit(self, name: str, train: pd.DataFrame, train_labels: list[str], validation: pd.DataFrame,
            validation_labels: list[str]) -> tuple[object, dict]:
        """Returns the classifier fitted on train and its parameters; the trained model chooses
        class_weight on validation."""
        if name == "tfidf":
            tuning = tune(self.classes, train, train_labels, validation, validation_labels, seed=self.seed)
            scores = {k: round(v, 3) for k, v in tuning.scores.items()}
            return tuning.best, {**tuning.best.params, "validation_macro_f1_by_class_weight": scores}
        return make_classifier(name, self.classes).fit(train, train_labels), {}

    def score(self, model: object, features: pd.DataFrame, labels: pd.Series) -> Evaluation:
        """Returns the Evaluation of the fitted model on one window."""
        return evaluate(self.classes, list(labels), model.predict(features), model.predict_proba(features))


def main(argv: Sequence[str] | None = None) -> int:
    """Trains from the lakehouse or a snapshot, prints the report and, with --track, logs it to MLflow."""
    from news.sections import SectionMap
    from news.training.snapshot import (
        DvcCli,
        SnapshotDataset,
        TrainingSnapshot,
        pointer_md5,
    )

    parser = argparse.ArgumentParser(prog="python -m news.training.run", description=__doc__.splitlines()[0])
    parser.add_argument("--as-of", type=utc_time, default=None, help="training time (default: end of the last loaded hour)")
    parser.add_argument("--model", choices=[*CLASSIFIERS, "both"], default="both", help="classifier to train")
    parser.add_argument("--snapshot", type=Path, default=None, help="train from this .dvc pointer, not the lakehouse")
    parser.add_argument("--track", action="store_true", help="snapshot the data and log the run to MLflow")
    parser.add_argument("--git-commit", default=None, help="commit of the code (default: GIT_COMMIT, else git HEAD)")
    parser.add_argument("--json", action="store_true", help="with --track, end with one JSON line of the MLflow ids")
    args = parser.parse_args(argv)
    models = CLASSIFIERS if args.model == "both" else (args.model,)
    git = None
    if args.track:
        from news.training.tracking import GitState
        git = GitState.read(commit=args.git_commit)
    snapshots = TrainingSnapshot(DvcCli())
    dvc_file = args.snapshot
    if dvc_file is not None:
        as_of = TrainingSnapshot.as_of(dvc_file)
        if args.as_of is not None and args.as_of != as_of:
            raise SystemExit(f"--as-of {args.as_of} differs from the snapshot's as_of {as_of}")
    else:
        dataset = lake_dataset()
        as_of = args.as_of or dataset.loaded_until()
        if not args.track:
            print(TrainingRun(dataset, SectionMap.load().classes).run(as_of, models).report())
            return 0
        dvc_file = snapshots.dvc.project / snapshots.export(dataset.build(as_of), as_of).dvc_file
    frame = snapshots.load(dvc_file)
    report = TrainingRun(SnapshotDataset(frame, as_of), SectionMap.load().classes).run(as_of, models)
    print(report.report())
    if git is not None:
        from news.training.tracking import Lineage, MlflowTracker
        lineage = Lineage.collect(git, pointer_md5(dvc_file), dvc_file, as_of)
        tracked = MlflowTracker(os.environ["MLFLOW_TRACKING_URI"]).log(report, lineage, frame.head(5))
        print(f"\nMLflow: parent run {tracked.parent_run_id}, data_version {lineage.data_version}, "
              f"git_commit {git.commit}{' (dirty)' if git.dirty else ''}")
        for name, run_id in tracked.run_ids.items():
            print(f"  {name}: run {run_id}, model {tracked.model_uris[name]}")
        if args.json:
            print(json.dumps({"parent_run_id": tracked.parent_run_id, "run_ids": tracked.run_ids,
                              "data_version": lineage.data_version, "git_commit": git.commit}))
    return 0


def lake_dataset() -> object:
    """Returns the TrainingDatasetBuilder over the lakehouse and the Feast offline store."""
    from news.cdc.raw import RawChangeWriter
    from news.clean import CleanArticlesTable
    from news.feature_store import LakehouseFeatureStore
    from news.features.training_dataset import TrainingDatasetBuilder
    from news.lake import S3Store

    return TrainingDatasetBuilder(RawChangeWriter(S3Store.from_env(os.environ)), CleanArticlesTable.from_env(os.environ),
                                  LakehouseFeatureStore.from_env(os.environ).open())


if __name__ == "__main__":
    sys.exit(main())
