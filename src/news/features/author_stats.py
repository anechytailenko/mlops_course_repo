"""The feature table features.author_stats and the task build_features (design 5.3; plan 5.7).

One row per author and day: event_timestamp = 00:00 UTC of day D+1, author_articles_30d and the
share of each of the 9 classes among the author's labelled articles first published in the 30 days
before event_timestamp, plus feature_version. An article counts only once its label is final
(final_at < event_timestamp, news.features.labels: one label per article, final 24 h after
publication), and an article deleted before it does not, so a row never uses a label the system
did not have or that could still change. staff (every article without a Guardian contributor)
gets no row: its shares would mix hundreds of people, so its drafts are served like an unknown
author's (prior, 0 articles). feature_version v2 (plan 5L, 2026-11-30): final labels, no staff;
v1 counted every publication and correction. It is the Feast offline store; materialize copies the
latest row of each author to the online store (step 6, Lab 4).

Partitions: event_date = the day of event_timestamp, i.e. the day from whose start the row holds
(in clean.articles event_date is the day a version happened; both are days of event time).

build_features runs in every hour of newsroom_cdc_hourly (plan 5T, T5: labels arrive late, a
replayed day about a day after it happened). The label of an article first published at p is
final at f = p + 24 h and counts in every row whose event_timestamp is after f and within 30 days
after p, so it touches the partitions f.date + 1 … (p + 30 days).date: for a live article only
future days (written by their own midnight run), for a replayed one past days. An article known
only from the snapshot counts from the day after its snapshot row. A run recomputes, in one query and one
overwrite, the partitions touched by the labels that arrived with its raw hour (ingested_hour),
the partitions missing between the first label and the end of the interval (the snapshot, a failed
run), and in the run ending at 00:00 UTC the new day D+1. Only partitions whose event_timestamp is
not after the end of the interval are written; later ones would miss labels still to come. Each
partition is recomputed whole from all of clean, so a rerun leaves the same rows. Assumption: a row
of a past day recomputed later holds what the newsroom knew at that time on the event-time axis
(a replayed label counts from its Guardian time), not what the lakehouse knew then.
"""

import os
from collections.abc import Mapping, Sequence
from datetime import UTC, date, datetime, time, timedelta
from pathlib import Path

import pyarrow as pa

from news.clean import CleanArticlesTable, CleanCatalog
from news.delta import PartitionedDeltaTable
from news.features.labels import STAFF_ID, labels_cte
from news.features.names import share_column
from news.lake import LAKE_BUCKET, delta_storage_options
from news.sections import SectionMap

AUTHOR_STATS_URI = f"s3://{LAKE_BUCKET}/features/author_stats"
FEATURE_VERSION = "v2"
WINDOW_DAYS = 30
SECTION_MAP_PATH = Path(__file__).resolve().parents[3] / "configs" / "section_map.yaml"


def author_stats_schema(classes: Sequence[str]) -> pa.Schema:
    """Returns the schema of features.author_stats for the given classes, in their order."""
    return pa.schema([
        pa.field("author_id", pa.string(), nullable=False),
        pa.field("event_timestamp", pa.timestamp("us", "UTC"), nullable=False),
        pa.field("author_articles_30d", pa.int64(), nullable=False),
        *(pa.field(share_column(c), pa.float64(), nullable=False) for c in classes),
        pa.field("feature_version", pa.string(), nullable=False),
        pa.field("event_date", pa.string(), nullable=False),
    ])


class AuthorStatsTable(PartitionedDeltaTable):
    """The Delta table features.author_stats: partition event_date (YYYY-MM-DD of event_timestamp)."""

    def __init__(self, classes: Sequence[str], uri: str = AUTHOR_STATS_URI, storage_options: Mapping[str, str] | None = None) -> None:
        """Takes the classes (they fix the share columns), the location and the storage options."""
        super().__init__(uri, author_stats_schema(classes), "event_date", storage_options)
        self.classes = tuple(classes)

    @classmethod
    def from_env(cls, classes: Sequence[str], env: Mapping[str, str] = os.environ) -> "AuthorStatsTable":
        """The table on MinIO, with the credentials of MINIO_*."""
        return cls(classes, AUTHOR_STATS_URI, delta_storage_options(env))


class AuthorStatsBuilder:
    """Computes one day of author_stats from clean.articles with DuckDB and overwrites its partition."""

    def __init__(self, clean: CleanArticlesTable, table: AuthorStatsTable, feature_version: str = FEATURE_VERSION) -> None:
        """Takes clean.articles, the feature table (its classes give the columns) and the version of
        the feature code written to every row."""
        self.clean = clean
        self.table = table
        self.feature_version = feature_version

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ, section_map: Path = SECTION_MAP_PATH) -> "AuthorStatsBuilder":
        """The builder on MinIO; the classes come from configs/section_map.yaml."""
        classes = SectionMap.load(section_map).classes
        return cls(CleanArticlesTable.from_env(env), AuthorStatsTable.from_env(classes, env))

    def rows(self, event_date: date) -> pa.Table:
        """Returns the rows of partition event_date: event_timestamp is 00:00 UTC of that date."""
        return self.rows_for([event_date])

    def rows_for(self, days: Sequence[date]) -> pa.Table:
        """Returns the rows of several partitions in one DuckDB query: for each day, the articles
        with a label final before its 00:00 and still alive then, first published over 30 days."""
        ats = [datetime.combine(d, time(), UTC) for d in sorted(set(days))]
        if not ats:
            return self.table.schema.empty_table()
        shares = ", ".join(f"count(*) FILTER (WHERE label = '{c}') / count(*) AS {share_column(c)}" for c in self.table.classes)
        query = f"""
            {labels_cte()},
            days AS (SELECT unnest($ats) AS at),
            known AS (SELECT days.at, labels.* FROM days JOIN labels ON labels.final_at < days.at),
            alive AS (
                SELECT days.at, a.article_id, a.is_deleted FROM days JOIN clean.articles a ON a.valid_from < days.at
                QUALIFY row_number() OVER (PARTITION BY days.at, a.article_id ORDER BY a.commit_lsn DESC, a.version_id DESC) = 1
            )
            SELECT author_id, k.at AS event_timestamp, count(*) AS author_articles_30d, {shares},
                   $version AS feature_version, strftime(k.at, '%Y-%m-%d') AS event_date
            FROM known k JOIN alive a ON a.at = k.at AND a.article_id = k.article_id
            WHERE NOT a.is_deleted AND k.author_id <> $staff AND k.published_at >= k.at - INTERVAL {WINDOW_DAYS} DAY AND k.published_at < k.at
            GROUP BY author_id, k.at
            ORDER BY event_date, author_id
        """
        return CleanCatalog(self.clean).arrow(query, {"ats": ats, "version": self.feature_version, "staff": STAFF_ID}).cast(self.table.schema)

    def build(self, event_date: date) -> dict:
        """Overwrites partition event_date (also with no rows) and returns a report for the task log."""
        return {"event_date": event_date.isoformat(), **self.build_days([event_date])}

    def build_days(self, days: Sequence[date]) -> dict:
        """Recomputes the partitions of days in one overwrite and returns a report for the task log."""
        days = sorted(set(days))
        written = self.table.overwrite_many([d.isoformat() for d in days], self.rows_for(days))
        return {"event_dates": [d.isoformat() for d in days], "authors": written, "feature_version": self.feature_version}

    def touched_days(self, ingested_hour: str, last: date) -> set[date]:
        """Returns the partitions up to last that the labels which arrived with ingested_hour change."""
        catalog = CleanCatalog(self.clean)
        labels = catalog.rows(f"{labels_cte()} SELECT greatest(final_at, valid_from) AS known_at, published_at "
                              "FROM labels WHERE ingested_hour = $h", {"h": ingested_hour})
        return {day for label in labels for day in _window(label["known_at"], label["published_at"], last)}

    def missing_days(self, last: date) -> set[date]:
        """Returns the partitions from the first one a label can reach up to last that the table lacks."""
        (row,) = CleanCatalog(self.clean).rows(
            f"{labels_cte()} SELECT min(greatest(final_at, valid_from)) AS first FROM labels")
        if row["first"] is None:
            return set()
        first = row["first"].astimezone(UTC).date() + timedelta(days=1)
        existing = self.table.partitions()
        return {first + timedelta(days=n) for n in range((last - first).days + 1)} - {date.fromisoformat(p) for p in existing}

    def for_interval(self, start: datetime, end: datetime) -> dict:
        """The task build_features for one run [start, end): recomputes the partitions touched by the
        hour's labels, the missing ones and, when end is 00:00 UTC, the new day; all not after end."""
        start, end = start.astimezone(UTC), end.astimezone(UTC)
        last = end.date()
        days = self.touched_days(start.strftime("%Y-%m-%dT%H"), last) | self.missing_days(last)
        if end.timetz() == time(tzinfo=UTC):
            days.add(last)
        if not days:
            return {"event_dates": [], "skipped": f"no new labels in hour {start:%Y-%m-%dT%H}"}
        return self.build_days(days)


def _window(known_at: datetime, published_at: datetime, last: date) -> list[date]:
    """Returns the days whose 00:00 row counts a label known at known_at (final_at, or the snapshot
    row's time when the article reached the lakehouse later) for an article first published at
    published_at, up to last."""
    first = known_at.astimezone(UTC).date() + timedelta(days=1)
    end = min((published_at + timedelta(days=WINDOW_DAYS)).astimezone(UTC).date(), last)
    return [first + timedelta(days=n) for n in range((end - first).days + 1)]
