"""MLflow tracking of a training run (design 6.1 "Version point", 6.4 "Reproducibility"; plan 8.3).

MlflowTracker logs a finished RunReport into the experiment news-section-classifier: one parent run
per training, one nested run per classifier (keyword, tfidf), so the baseline and the model of the
same examples sit side by side. Every run carries the Lineage tags, the two identifiers design 6.4
asks for and everything else a rebuild needs:

* git_commit (and git_dirty): the code; GitState reads it from git, or takes it from GIT_COMMIT
  where the repository is not mounted (the Airflow container, plan 8.5). git_dirty is true when
  the working tree is not exactly the commit: a changed tracked file or a new file git does not
  ignore (a module the code imports but the commit lacks makes the commit unreproducible too);
* data_version: the md5 of the DVC snapshot the run trained from (news.training.snapshot), its
  .dvc pointer logged as an artifact of the parent run;
* as_of, split, feature_service, feature_version, section_map_version, keyword_lexicon_version.

A nested run logs the classifier's params, Evaluation.metrics of validation and test (the model
also baseline_test_macro_f1 and gain_over_baseline), its report, the confusion matrices (CSV and
PNG), AuthorDefaults and the model itself as the pyfunc SectionClassifierModel with signature and
input example. Adapter: the rest of training never imports mlflow.
"""

import json
import os
import subprocess
from collections.abc import Mapping
from dataclasses import dataclass
from datetime import datetime
from importlib.metadata import version
from pathlib import Path

import mlflow
import pandas as pd
import yaml
from matplotlib.figure import Figure
from mlflow.models import infer_signature

from news.features.author_stats import FEATURE_VERSION
from news.features.definitions import FEATURE_SERVICE
from news.sections import SectionMap
from news.training.keywords import KEYWORDS_PATH
from news.training.model import SectionClassifierModel, requests_from_examples
from news.training.run import BASELINE, ModelResult, RunReport

REPO = Path(__file__).resolve().parents[3]
EXPERIMENT = "news-section-classifier"
MODEL_REQUIREMENTS = ("mlflow", "scikit-learn", "pandas", "numpy", "pyyaml", "cloudpickle")


class LineageError(RuntimeError):
    """A tracked run is missing one of its identifiers (the git commit)."""


@dataclass(frozen=True)
class GitState:
    """The commit of the code and whether the working tree differs from it: changed or untracked,
    not ignored files (None: unknown, no git)."""

    commit: str
    dirty: bool | None

    @classmethod
    def read(cls, repo: Path = REPO, commit: str | None = None) -> "GitState":
        """Returns the commit given (or GIT_COMMIT, or HEAD of repo) and the dirty flag from git
        status (git-ignored files such as .env and the snapshot data do not count); without git (the
        trainer image) GIT_DIRTY, which make trainer-image bakes in with GIT_COMMIT, else unknown. Raises LineageError when there is no commit at all, or when a commit is given and
        the repository is at another one."""
        head = _git(repo, "rev-parse", "HEAD")
        commit = commit or os.environ.get("GIT_COMMIT") or head
        if not commit:
            raise LineageError("no git commit: pass --git-commit or GIT_COMMIT")
        if head is not None and not head.startswith(commit) and not commit.startswith(head):
            raise LineageError(f"git commit {commit} given, but the repository is at {head}")
        status = _git(repo, "status", "--porcelain", "--untracked-files=all")
        if status is None:
            return cls(commit, {"true": True, "false": False}.get(os.environ.get("GIT_DIRTY", "")))
        return cls(commit, bool(status))


@dataclass(frozen=True)
class Lineage:
    """The tags every run of one training carries: code, data and feature versions."""

    git: GitState
    data_version: str
    dvc_file: Path
    as_of: datetime
    section_map: SectionMap
    keyword_lexicon_version: int
    feature_service: str = FEATURE_SERVICE
    feature_version: str = FEATURE_VERSION

    @classmethod
    def collect(cls, git: GitState, data_version: str, dvc_file: Path, as_of: datetime,
                section_map: SectionMap | None = None, lexicon: Path = KEYWORDS_PATH) -> "Lineage":
        """Takes the commit and the snapshot; reads the versions of the section map and the lexicon."""
        section_map = section_map or SectionMap.load()
        return cls(git, data_version, dvc_file, as_of, section_map, int(yaml.safe_load(lexicon.read_text())["version"]))

    def tags(self) -> dict[str, str]:
        """Returns the tags as strings, the keys design 6.4 and plan 8.3 name."""
        return {
            "git_commit": self.git.commit,
            "git_dirty": "unknown" if self.git.dirty is None else str(self.git.dirty).lower(),
            "data_version": self.data_version,
            "dvc_file": self.dvc_file.name,
            "as_of": self.as_of.isoformat(),
            "feature_service": self.feature_service,
            "feature_version": self.feature_version,
            "section_map_version": f"{self.section_map.version}:{self.section_map.digest}",
            "keyword_lexicon_version": str(self.keyword_lexicon_version),
        }


@dataclass(frozen=True)
class TrackedRun:
    """The ids MLflow gave one training: the parent run, the nested run and model URI per classifier."""

    parent_run_id: str
    run_ids: dict[str, str]
    model_uris: dict[str, str]


class MlflowTracker:
    """Logs a RunReport to MLflow as one parent run with a nested run per classifier (Adapter)."""

    def __init__(self, tracking_uri: str, experiment: str = EXPERIMENT, artifact_location: str | None = None) -> None:
        """Takes the tracking server (or a database URI in tests), the experiment and, for a new
        experiment only, where its artifacts go (default: what the server decides)."""
        self.tracking_uri = tracking_uri
        self.experiment = experiment
        self.artifact_location = artifact_location

    def experiment_id(self) -> str:
        """Returns the id of the experiment, creating it on first use."""
        mlflow.set_tracking_uri(self.tracking_uri)
        found = mlflow.get_experiment_by_name(self.experiment)
        if found is not None:
            return found.experiment_id
        return mlflow.create_experiment(self.experiment, artifact_location=self.artifact_location)

    def log(self, report: RunReport, lineage: Lineage, examples: pd.DataFrame,
            extra_tags: Mapping[str, str] | None = None) -> TrackedRun:
        """Logs the run; examples are a few training_dataset rows, the input example of the models;
        extra_tags go on every run (a reproduction adds reproduces=<run_id>)."""
        experiment_id = self.experiment_id()
        tags = {**lineage.tags(), "split": json.dumps(report.split.describe(), ensure_ascii=False), **(extra_tags or {})}
        requests = requests_from_examples(examples, report.defaults.classes)
        with mlflow.start_run(experiment_id=experiment_id, run_name=f"train as_of={report.as_of:%Y-%m-%dT%H}",
                              tags=tags) as parent:
            mlflow.log_params({"as_of": report.as_of.isoformat(), "models": ",".join(report.results),
                               **{f"{part}_examples": n for part, n in report.sizes.items()}})
            mlflow.log_artifact(str(lineage.dvc_file), artifact_path="data")
            mlflow.log_text(report.report(), "report.txt")
            mlflow.log_dict(dict(report.defaults.priors), "author_defaults.json")
            run_ids, model_uris = {}, {}
            for name, result in report.results.items():
                run_ids[name], model_uris[name] = self.log_model_run(report, result, tags, requests, experiment_id)
        return TrackedRun(parent.info.run_id, run_ids, model_uris)

    def log_model_run(self, report: RunReport, result: ModelResult, tags: dict[str, str], requests: pd.DataFrame,
                      experiment_id: str) -> tuple[str, str]:
        """Logs one classifier as a nested run; returns its run id and model URI."""
        role = "baseline" if result.name == BASELINE else "candidate"
        with mlflow.start_run(experiment_id=experiment_id, run_name=result.name, nested=True,
                              tags={**tags, "model": result.name, "role": role}) as run:
            mlflow.log_params({k: _param(v) for k, v in result.params.items()})
            mlflow.log_metrics({**result.validation.metrics("validation_"), **result.test.metrics("test_"),
                                **self.baseline_metrics(report, result)})
            mlflow.log_text("\n".join([result.validation.report("validation"), result.test.report("test")]), "report.txt")
            mlflow.log_dict(dict(report.defaults.priors), "author_defaults.json")
            for window, evaluation in (("validation", result.validation), ("test", result.test)):
                mlflow.log_text(evaluation.confusion.to_csv(), f"confusion_{window}.csv")
                mlflow.log_figure(confusion_figure(evaluation.confusion, f"{result.name}, {window}"),
                                  f"confusion_{window}.png")
            model = SectionClassifierModel(result.model, report.defaults)
            info = mlflow.pyfunc.log_model(
                name="model", python_model=model, signature=infer_signature(requests, model.predict(None, requests)),
                input_example=requests, pip_requirements=[f"{p}=={version(p)}" for p in MODEL_REQUIREMENTS],
                code_paths=[str(REPO / "src" / "news")],
            )
        return run.info.run_id, info.model_uri

    def baseline_metrics(self, report: RunReport, result: ModelResult) -> dict[str, float]:
        """Returns the baseline's test macro-F1 and the gain over it, for a model other than the baseline."""
        if result.name == BASELINE or BASELINE not in report.results:
            return {}
        baseline = report.results[BASELINE].test.macro_f1
        return {"baseline_test_macro_f1": baseline, "gain_over_baseline": result.test.macro_f1 - baseline}


def confusion_figure(confusion: pd.DataFrame, title: str) -> Figure:
    """Returns the confusion matrix as a heatmap with counts (rows true, columns predicted)."""
    figure = Figure(figsize=(7, 6))
    axes = figure.subplots()
    axes.imshow(confusion.to_numpy(), cmap="Blues")
    axes.set_xticks(range(len(confusion.columns)), confusion.columns, rotation=45, ha="right")
    axes.set_yticks(range(len(confusion.index)), confusion.index)
    axes.set_xlabel("predicted")
    axes.set_ylabel("true")
    axes.set_title(title)
    for (i, j), count in pd.DataFrame(confusion.to_numpy()).stack().items():
        axes.text(j, i, int(count), ha="center", va="center", fontsize=8)
    figure.tight_layout()
    return figure


def _param(value: object) -> str:
    """Returns a parameter value as MLflow stores it; a dict becomes JSON."""
    return json.dumps(value, sort_keys=True) if isinstance(value, dict) else str(value)


def _git(repo: Path, *args: str) -> str | None:
    """Returns the stripped output of a git command in repo, or None without git or a repository."""
    try:
        result = subprocess.run(["git", *args], cwd=repo, capture_output=True, text=True, check=False)
    except FileNotFoundError:
        return None
    return result.stdout.strip() if result.returncode == 0 else None
