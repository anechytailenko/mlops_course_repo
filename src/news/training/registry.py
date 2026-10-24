"""The model registry: a tracked model becomes a version of news-section-classifier with an alias
(design 5.5 "Promotion", 6.1 "Version point", 6.4 "Reproducibility"; plan 8.4).

ModelRegistry.register takes the nested run of the trained model (role candidate, plan 8.3) and
registers its pyfunc as a new version (never a reproduction run, tag reproduces, plan 8.6). The version carries the tags a rebuild and a promotion
need: run_id, git_commit, git_dirty, data_version, as_of, feature_service, section_map_version,
test_macro_f1, baseline_test_macro_f1 and gain_over_baseline. Registering the same run twice
returns the version it already has.

Alias (decided 2026-12-01): the version becomes @champion only when there is no champion yet, its
gain over the keyword baseline on test is at least 0.10 (design 2, 5.4) and its run was trained
from a clean commit (git_dirty false), so the champion can always be rebuilt from git_commit and
data_version. Any other version becomes @challenger. Moving @champion from one version to another
is a human decision (design 5.5); the automatic comparison gate comes in step 10.

    python -m news.training.registry register RUN_ID      (make register RUN_ID=…)
    python -m news.training.registry show                 (make models)
"""

import argparse
import json
import os
import sys
from collections.abc import Sequence
from dataclasses import dataclass

from mlflow import MlflowClient
from mlflow.exceptions import MlflowException

from news.training.run import TARGET_OVER_BASELINE

MODEL_NAME = "news-section-classifier"
CHAMPION = "champion"
CHALLENGER = "challenger"
RUN_TAGS = ("git_commit", "git_dirty", "data_version", "as_of", "feature_service", "feature_version",
            "section_map_version")
RUN_METRICS = ("test_macro_f1", "baseline_test_macro_f1", "gain_over_baseline")


class RegistrationError(ValueError):
    """The run cannot be registered: not a trained model's run, or without its logged model."""


@dataclass(frozen=True)
class Registration:
    """One registered version: its number, the alias it got and why."""

    name: str
    version: str
    alias: str
    reason: str
    new: bool


class ModelRegistry:
    """Registers tracked models as versions of one registered model and sets their alias."""

    def __init__(self, client: MlflowClient, name: str = MODEL_NAME, min_gain: float = TARGET_OVER_BASELINE) -> None:
        """Takes an MlflowClient on the tracking server, the registered model and the champion bar."""
        self.client = client
        self.name = name
        self.min_gain = min_gain

    def register(self, run_id: str) -> Registration:
        """Registers the model of the run (once) and gives it @champion or @challenger."""
        run = self.client.get_run(run_id)
        if run.data.tags.get("role") != "candidate":
            raise RegistrationError(f"run {run_id} is not a trained model's run (role {run.data.tags.get('role')!r})")
        if "reproduces" in run.data.tags:
            raise RegistrationError(f"run {run_id} reproduces run {run.data.tags['reproduces']}; register that run instead")
        existing = self.version_of(run_id)
        if existing is not None:
            aliases = self.client.get_model_version(self.name, existing.version).aliases or ["none"]
            return Registration(self.name, str(existing.version), aliases[0], "already registered", False)
        tags = {**{k: run.data.tags[k] for k in RUN_TAGS if k in run.data.tags},
                **{k: f"{run.data.metrics[k]:.4f}" for k in RUN_METRICS if k in run.data.metrics}, "run_id": run_id}
        self.ensure_model()
        version = str(self.client.create_model_version(self.name, self.model_uri(run), run_id=run_id, tags=tags).version)
        alias, reason = self.alias_for(run)
        self.client.set_registered_model_alias(self.name, alias, version)
        return Registration(self.name, version, alias, reason, True)

    def alias_for(self, run: object) -> tuple[str, str]:
        """Returns the alias of a new version and the reason: champion only for the first clean
        version that beats the baseline by min_gain."""
        gain = run.data.metrics.get("gain_over_baseline")
        if self.champion() is not None:
            return CHALLENGER, "a champion exists; moving it is a human decision"
        if gain is None or gain < self.min_gain:
            return CHALLENGER, f"gain over the baseline {gain} < {self.min_gain}"
        if run.data.tags.get("git_dirty") != "false":
            return CHALLENGER, f"git_dirty is {run.data.tags.get('git_dirty')}: not rebuildable from git_commit"
        return CHAMPION, f"first version, gain over the baseline {gain:.3f} ≥ {self.min_gain}, clean commit"

    def champion(self) -> object | None:
        """Returns the version with @champion, or None."""
        try:
            return self.client.get_model_version_by_alias(self.name, CHAMPION)
        except MlflowException:
            return None

    def version_of(self, run_id: str) -> object | None:
        """Returns the version already registered from run_id, or None."""
        found = self.client.search_model_versions(f"name = '{self.name}' and run_id = '{run_id}'")
        return found[0] if found else None

    def ensure_model(self) -> None:
        """Creates the registered model on first use."""
        try:
            self.client.get_registered_model(self.name)
        except MlflowException:
            self.client.create_registered_model(self.name, description="Section suggestion for Newsroom drafts (design 1).")

    def model_uri(self, run: object) -> str:
        """Returns models:/<model_id> of the pyfunc logged in the run; raises when there is none."""
        models = self.client.search_logged_models(experiment_ids=[run.info.experiment_id],
                                                  filter_string=f"source_run_id = '{run.info.run_id}'")
        if not models:
            raise RegistrationError(f"run {run.info.run_id} has no logged model")
        return f"models:/{models[0].model_id}"

    def versions(self) -> list[str]:
        """Returns one line per version: number, aliases and the lineage tags."""
        lines = []
        for found in sorted(self.client.search_model_versions(f"name = '{self.name}'"), key=lambda v: int(v.version)):
            v = self.client.get_model_version(self.name, found.version)
            aliases = ",".join(f"@{a}" for a in v.aliases) or "-"
            lines.append(f"{self.name} v{v.version} {aliases}  run {v.tags.get('run_id')}  as_of {v.tags.get('as_of')}  "
                         f"data_version {v.tags.get('data_version')}  git_commit {v.tags.get('git_commit', '')[:8]}  "
                         f"test_macro_f1 {v.tags.get('test_macro_f1')}  gain {v.tags.get('gain_over_baseline')}")
        return lines


def main(argv: Sequence[str] | None = None) -> int:
    """register RUN_ID: registers the model of a run; show: lists the versions and their aliases."""
    parser = argparse.ArgumentParser(prog="python -m news.training.registry", description=__doc__.splitlines()[0])
    commands = parser.add_subparsers(dest="command", required=True)
    register = commands.add_parser("register", help="register the model of a tracked run")
    register.add_argument("run_id")
    register.add_argument("--json", action="store_true", help="end with one JSON line: name, version, alias")
    commands.add_parser("show", help="list the versions and their aliases")
    args = parser.parse_args(argv)
    registry = ModelRegistry(MlflowClient(os.environ["MLFLOW_TRACKING_URI"]))
    if args.command == "register":
        try:
            r = registry.register(args.run_id)
        except RegistrationError as error:
            print(f"not registered: {error}", file=sys.stderr)
            return 1
        print(f"{r.name} v{r.version} @{r.alias}: {r.reason}" + ("" if r.new else " (nothing changed)"))
        if args.json:
            print(json.dumps({"name": r.name, "version": r.version, "alias": r.alias, "new": r.new}))
    else:
        print("\n".join(registry.versions()) or f"no versions of {registry.name}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
