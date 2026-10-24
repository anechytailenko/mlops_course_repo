"""transform and load of newsroom_cdc_hourly: raw articles changes -> clean.articles (design 5.2; plan 5.6).

transform turns the hour's raw changes of articles (text, as PostgreSQL sent them) into typed
versions and stages them as Parquet in lake/staging/clean_articles/hour=H/; load merges them into
the Delta table clean.articles, partitioned by the day of the event (design 5.2 "Two clocks"). The
first runs also stage the initial snapshot (version 0, ingested_hour "snapshot") while clean holds
none of it. Staging is replaced whole and a version is never inserted twice, so a rerun of the hour
gives the same rows. Assumption: a version is immutable, so a wrong row from a bug is not fixed by a
rerun but by Init lakehouse.
"""

import io
import os
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from datetime import UTC, datetime

import pyarrow as pa
import pyarrow.parquet as pq

from news.cdc.lsn import Lsn
from news.cdc.raw import PARQUET, RawChangeWriter, hour_label
from news.clean import ARTICLES_SCHEMA, SNAPSHOT, CleanArticlesTable
from news.lake import ObjectStore, S3Store

STAGING_PREFIX = "staging/clean_articles"
TIMESTAMPS = ("suggested_at", "published_at", "created_at", "updated_at")
VERSIONED_OPS = frozenset({"I", "U", "D", "S"})


class ArticleVersions:
    """Typed versions from raw rows: version_id = LSN of the change, commit_lsn = end of its
    transaction (the order in which versions became visible), valid_from = event time (updated_at
    of the row; for a D, which carries the old row, the commit time), committed_at = commit time,
    event_date = UTC day of valid_from, is_deleted for a D. Rows of the same (article_id,
    version_id) are kept once. T (TRUNCATE) rows carry no article and are left out; Init resets the
    lakehouse instead."""

    def build(self, rows: Iterable[Mapping[str, object]], hour: str) -> pa.Table:
        """Takes raw rows of articles and the raw hour label (or snapshot); returns a table of
        ARTICLES_SCHEMA."""
        versions, seen = [], set()
        for row in rows:
            if row["_op"] not in VERSIONED_OPS:
                continue
            key = (row["id"], Lsn.parse(str(row["_lsn"])).value)
            if key in seen:
                continue
            seen.add(key)
            versions.append(self._version(row, key[1], hour))
        versions.sort(key=lambda v: (v["commit_lsn"], v["version_id"]))
        return pa.Table.from_pylist(versions, schema=ARTICLES_SCHEMA)

    def _version(self, row: Mapping[str, object], version_id: int, hour: str) -> dict:
        """Returns one typed version from one raw row (validate has already checked the types)."""
        committed = _utc(row["_commit_ts"])
        valid_from = committed if row["_op"] == "D" else _timestamp(row.get("updated_at")) or committed
        return {
            "article_id": row["id"], "version_id": version_id, "commit_lsn": Lsn.parse(str(row["_end_lsn"])).value,
            "lsn": row["_lsn"], "op": row["_op"], "valid_from": valid_from, "committed_at": committed,
            "ingested_hour": hour, "is_deleted": row["_op"] == "D",
            **{name: row.get(name) for name in ("author_id", "status", "headline", "standfirst", "body", "suggested_section",
                                                 "suggestion_model_version", "section_id", "published_by")},
            "suggestion_shown": None if row.get("suggestion_shown") is None else row["suggestion_shown"] == "t",
            "lock_version": None if row.get("lock_version") is None else int(str(row["lock_version"])),
            **{name: _timestamp(row.get(name)) for name in TIMESTAMPS},
            "replayed": None if row.get("replayed") is None else row["replayed"] == "t",
            "event_date": valid_from.astimezone(UTC).date().isoformat(),
        }


@dataclass(frozen=True)
class StepReport:
    """Rows per raw label (the hour, or snapshot) that a step staged, or inserted into clean."""

    hour: str
    partitions: dict[str, int] = field(default_factory=dict)

    def summary(self) -> dict:
        """Returns the report as a plain dict for XCom and the task log."""
        return {"hour": self.hour, "partitions": self.partitions, "rows": sum(self.partitions.values())}


class CleanArticlesJob:
    """The transform and load tasks for one hour (Template: read raw -> stage -> merge)."""

    def __init__(self, raw: RawChangeWriter, staging: ObjectStore, table: CleanArticlesTable,
                 versions: ArticleVersions | None = None) -> None:
        """Takes raw, the store for staging files, the clean table and the version builder."""
        self.raw = raw
        self.staging = staging
        self.table = table
        self.versions = versions or ArticleVersions()

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ) -> "CleanArticlesJob":
        """The job on MinIO: raw/newsroom, staging/ and clean/articles of the bucket lake."""
        store = S3Store.from_env(env)
        return cls(RawChangeWriter(store), store, CleanArticlesTable.from_env(env))

    def staging_key(self, hour: datetime, label: str) -> str:
        """Returns the staging file of partition label for the run of hour."""
        return f"{STAGING_PREFIX}/hour={hour_label(hour)}/{label}.parquet"

    def transform(self, hour: datetime) -> StepReport:
        """Stages the typed versions of the hour, and of the snapshot while clean holds none of it."""
        if not self.raw.has_hour(hour):
            raise LookupError(f"hour {hour_label(hour)} is not in raw: extract has not written it")
        sources = {hour_label(hour): self.raw.read_hour(hour).get("articles", [])}
        if self.raw.has_snapshot() and not self.table.ingested(SNAPSHOT):
            sources[SNAPSHOT] = self.raw.read_snapshot("articles")
        staged = {}
        for label, rows in sources.items():
            versions = self.versions.build(rows, label)
            self.staging.put(self.staging_key(hour, label), _parquet(versions), PARQUET)
            staged[label] = versions.num_rows
        return StepReport(hour_label(hour), staged)

    def load(self, hour: datetime) -> StepReport:
        """Merges each staged file into clean.articles and reports the versions that were new (0 for
        a rerun); the versions land in the partitions of their event days."""
        prefix = f"{STAGING_PREFIX}/hour={hour_label(hour)}/"
        keys = self.staging.keys(prefix)
        if self.staging_key(hour, hour_label(hour)) not in keys:
            raise LookupError(f"nothing staged for hour {hour_label(hour)}: run transform first")
        loaded = {}
        for key in keys:
            label = key.removeprefix(prefix).removesuffix(".parquet")
            loaded[label] = self.table.add(pq.read_table(io.BytesIO(self.staging.get(key))))
        return StepReport(hour_label(hour), loaded)


def _timestamp(value: object) -> datetime | None:
    """Parses a timestamptz in PostgreSQL text form (or takes a datetime); None stays None."""
    if value is None:
        return None
    return _utc(value if isinstance(value, datetime) else datetime.fromisoformat(str(value)))


def _utc(value: datetime) -> datetime:
    """Returns value in UTC; a naive value is taken as UTC."""
    return value.replace(tzinfo=UTC) if value.tzinfo is None else value.astimezone(UTC)


def _parquet(table: pa.Table) -> bytes:
    """Encodes a table as zstd Parquet."""
    buffer = io.BytesIO()
    pq.write_table(table, buffer, compression="zstd")
    return buffer.getvalue()
