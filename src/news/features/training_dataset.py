"""training_dataset: entity_df with the author features joined point in time by Feast (design 5.3
"Feature table and point-in-time correctness", 5.4; plan 6.3).

For every example of entity_df (news.features.entity_df: one article whose label is final at the
training time as_of) Feast's get_historical_features takes, through the feature service
section_classifier_v1, the latest features.author_stats row of the same author whose
event_timestamp is not after the example's event_timestamp and not older than the TTL (48 h). An
example without such a row (staff, a new author, a gap) keeps its row with empty author features;
article_features (plan 6.4) gives them the defaults. The result has exactly the rows of entity_df.

as_of (design 5.4, decided 2026-12-01): the training time, a parameter of the run. It must not be
later than the end of the last hour loaded into clean.articles, or a label final before as_of
could still be on its way and the same as_of would later give another set; by default it is that
end. "Loaded" is read from the lake itself: the newest raw hour with a manifest (extract writes one
every hour, also an hour without changes), unless the newest hour with article changes is not in
clean yet (its load has not run or failed): then loading ends where that hour starts. Nothing is written here: train_classifier (plan 8) exports the set to DVC.

    python -m news.features.training_dataset [--as-of 2026-10-01]   (make training-dataset AS_OF=…)
"""

import argparse
import os
import sys
from collections.abc import Sequence
from datetime import datetime

import pandas as pd

from news.cdc.raw import RawChangeWriter
from news.clean import CleanArticlesTable
from news.features.definitions import FEATURE_SERVICE
from news.features.entity_df import NewsroomExamples, utc_time
from news.features.loaded import loaded_until
from news.lake import S3Store

AUTHOR_FEATURE = "author_articles_30d"


class AsOfTooLateError(ValueError):
    """as_of is later than the end of the last hour loaded into clean.articles."""


class TrainingDatasetBuilder:
    """Builds training_dataset for one as_of (Template: entity_df -> point-in-time join -> order)."""

    def __init__(self, raw: RawChangeWriter, clean: CleanArticlesTable, feature_store: object,
                 feature_service: str = FEATURE_SERVICE) -> None:
        """Takes raw (its manifests say which hours are complete), clean.articles, an opened Feast
        FeatureStore with the definitions applied and the feature service whose features are joined."""
        self.raw = raw
        self.clean = clean
        self.examples = NewsroomExamples(clean)
        self.feature_store = feature_store
        self.feature_service = feature_service

    def loaded_until(self) -> datetime | None:
        """Returns the end of the last raw hour whose changes are in clean.articles (news.features.loaded),
        or None before the first hour."""
        return loaded_until(self.raw, self.clean)

    def build(self, as_of: datetime | None = None) -> pd.DataFrame:
        """Returns the examples final at as_of (default: loaded_until) with the author features, one
        row per example, oldest first. Raises AsOfTooLateError for an as_of after loaded_until."""
        loaded = self.loaded_until()
        as_of = as_of or loaded
        if as_of is None or (loaded is not None and as_of > loaded):
            raise AsOfTooLateError(f"as_of {as_of} is after the last loaded hour of clean.articles (ends {loaded})")
        entity_df = self.examples.build(as_of)
        if entity_df.empty:
            return entity_df
        service = self.feature_store.get_feature_service(self.feature_service)
        joined = self.feature_store.get_historical_features(entity_df=entity_df, features=service).to_df()
        return joined.sort_values(["event_timestamp", "article_id"], ignore_index=True)


def describe(frame: pd.DataFrame, as_of: datetime | None) -> str:
    """Returns a short summary: as_of, rows, how many have author features, rows per label."""
    if frame.empty:
        return f"as_of {as_of}: 0 examples"
    with_author = int(frame[AUTHOR_FEATURE].notna().sum())
    labels = ", ".join(f"{k} {v}" for k, v in frame.label.value_counts().items())
    return (f"as_of {as_of}: {len(frame)} examples, {with_author} with author features, "
            f"{len(frame) - with_author} without (staff, new author or no row within the TTL)\n  by label: {labels}")


def main(argv: Sequence[str] | None = None) -> int:
    """Builds training_dataset from clean.articles and Feast on MinIO and prints a summary."""
    from news.feature_store import LakehouseFeatureStore

    parser = argparse.ArgumentParser(prog="python -m news.features.training_dataset", description=__doc__.splitlines()[0])
    parser.add_argument("--as-of", type=utc_time, default=None, help="training time (default: end of the last loaded hour)")
    parser.add_argument("--rows", type=int, default=5, help="examples to print")
    args = parser.parse_args(argv)
    builder = TrainingDatasetBuilder(RawChangeWriter(S3Store.from_env(os.environ)), CleanArticlesTable.from_env(os.environ),
                                     LakehouseFeatureStore.from_env(os.environ).open())
    as_of = args.as_of or builder.loaded_until()
    frame = builder.build(as_of)
    print(describe(frame, as_of))
    columns = ["article_id", "author_id", "event_timestamp", "label", AUTHOR_FEATURE]
    print(frame[columns].head(args.rows).to_string(index=False) if not frame.empty else "")
    return 0


if __name__ == "__main__":
    sys.exit(main())
