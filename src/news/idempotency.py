"""Idempotency check of newsroom_cdc_hourly (plan 9.2, design 5.2 "Why it is idempotent"): the row
counts of one hour in raw, clean.articles and features.author_stats, saved before a rerun of that
hour and compared after it.

The rows must be equal; the Delta versions are printed too, so the check shows that the rerun did
write (author_stats partitions are overwritten, a new commit) and still left the same rows.
"""

import argparse
import json
import os
import sys
from collections.abc import Sequence
from dataclasses import asdict, dataclass
from datetime import UTC, datetime
from pathlib import Path

from news.cdc.raw import RAW_PREFIX, RawChangeWriter
from news.clean import CleanArticlesTable
from news.delta import PartitionedDeltaTable
from news.features.author_stats import AuthorStatsTable
from news.lake import S3Store
from news.sections import SectionMap


@dataclass(frozen=True)
class HourCounts:
    """Row counts of one raw hour in every layer, and the Delta versions of the two tables."""

    hour: str
    raw: dict[str, int]
    clean_ingested: int
    clean_total: int
    features_rows: int
    features_partitions: int
    clean_version: int
    features_version: int

    def rows(self) -> dict:
        """Returns the counts that a rerun must not change (everything but the Delta versions)."""
        return {k: v for k, v in asdict(self).items() if not k.endswith("_version")}

    def lines(self) -> list[str]:
        """Returns the counts as aligned lines for the terminal."""
        raw = ", ".join(f"{table}={rows}" for table, rows in self.raw.items()) or "no changes"
        return [f"hour {self.hour}",
                f"  raw                       {raw}",
                (f"  clean.articles            {self.clean_ingested} versions ingested this hour, {self.clean_total} in total"
                 f"  (Delta version {self.clean_version})"),
                (f"  features.author_stats     {self.features_rows} rows in {self.features_partitions} partitions"
                 f"  (Delta version {self.features_version})")]


class LayerCounter:
    """Counts the rows of one hour in raw, clean and features (Adapter over the three stores)."""

    def __init__(self, raw: RawChangeWriter, clean: CleanArticlesTable, features: PartitionedDeltaTable) -> None:
        """Takes the raw writer, clean.articles and features.author_stats."""
        self.raw = raw
        self.clean = clean
        self.features = features

    def count(self, hour: datetime) -> HourCounts:
        """Returns the counts of hour: raw rows per table from the hour's manifest, clean versions with
        that ingested_hour and in total, author_stats rows and partitions in total."""
        manifest = self.raw.manifest(hour)
        if manifest is None:
            raise ValueError(f"hour {hour:%Y-%m-%dT%H} is not in raw: run newsroom_cdc_hourly for it first")
        label = f"{hour:%Y-%m-%dT%H}"
        return HourCounts(label, {t: info["rows"] for t, info in manifest["tables"].items()},
                          self.clean.ingested(label), self.clean.count(), self.features.count(),
                          len(self.features.partitions()), self.clean.version(), self.features.version())


def compare(before: dict, after: HourCounts) -> list[str]:
    """Takes the saved counts and the new ones; returns one line per count that differs (empty: the
    rerun was idempotent)."""
    now = after.rows()
    return [f"{name}: before {before.get(name)}, after {value}" for name, value in now.items() if before.get(name) != value]


def main(argv: Sequence[str] | None = None) -> int:
    """make idempotency-check HOUR=… [SAVE=file] [AGAINST=file]: prints the counts, saves them as JSON,
    or compares them with a saved file (exit 1 when a count changed)."""
    parser = argparse.ArgumentParser(prog="python -m news.idempotency", description=__doc__.splitlines()[0])
    parser.add_argument("--hour", required=True, help="raw hour YYYY-MM-DDTHH, e.g. 2026-11-30T18")
    parser.add_argument("--save", type=Path, help="write the counts to this JSON file")
    parser.add_argument("--against", type=Path, help="compare with counts saved before the rerun")
    args = parser.parse_args(argv)
    hour = datetime.strptime(args.hour, "%Y-%m-%dT%H").replace(tzinfo=UTC)
    counter = LayerCounter(RawChangeWriter(S3Store.from_env(os.environ), RAW_PREFIX), CleanArticlesTable.from_env(os.environ),
                           AuthorStatsTable.from_env(SectionMap.load().classes, os.environ))
    try:
        counts = counter.count(hour)
    except ValueError as error:
        print(f"error: {error}", file=sys.stderr)
        return 1
    print("\n".join(counts.lines()))
    if args.save:
        args.save.write_text(json.dumps(asdict(counts), indent=2) + "\n")
        print(f"saved to {args.save}")
    if args.against:
        changed = compare(json.loads(args.against.read_text()), counts)
        print("\n".join(f"  CHANGED {line}" for line in changed) if changed else
              f"identical to {args.against}: every row count is the same")
        return 1 if changed else 0
    return 0


if __name__ == "__main__":
    sys.exit(main())
