"""quality_check, the last task of newsroom_cdc_hourly: are the written tables consistent and fresh
(design 5.2 step 6, 6.6; plan 5.8).

validate guards the input (raw before clean); quality_check guards the result:

* reconciliation: the hour's raw articles changes and the clean versions that arrived with that
  hour (ingested_hour, whatever their event days) are the same count (nothing lost or doubled
  between layers); the snapshot too.
* slot lag: the WAL that lake_cdc holds back stays under 256 MB (the alert of design 6.6).
* freshness: hours from the newest committed_at in clean to the end of the interval (the delay of
  the lakehouse; event times of a replay are older by design). It is reported,
  not enforced: a quiet newsroom has old versions and nothing is wrong. The > 2 h alert on it is in
  Grafana (Lab 4).
* author_stats, for every partition build_features wrote in the run: one row per author with an
  article published in the 30 days before event_timestamp, at least 24 h before it (its label is
  final, design F4), not staff, and still alive (read from clean's versions, not from the label rule
  build_features used), one row per author, shares that sum to 1.

Any failed check fails the run (without a retry: a retry reads the same data). Nothing is rolled
back; rerunning the hour inserts no version twice.
"""

import math
import os
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field
from datetime import UTC, datetime, time

import psycopg

from news.cdc.raw import RawChangeWriter, hour_label
from news.cdc.slot import ReplicationSlot
from news.cdc.transform import VERSIONED_OPS
from news.clean import SNAPSHOT, CleanArticlesTable, CleanCatalog
from news.config import NEWSROOM_DATABASE, PostgresSettings
from news.features.author_stats import (
    SECTION_MAP_PATH,
    WINDOW_DAYS,
    AuthorStatsTable,
    share_column,
)
from news.features.labels import STAFF_ID
from news.lake import S3Store
from news.sections import SectionMap

MAX_SLOT_LAG_BYTES = 256 * 1024 * 1024
FRESHNESS_HOURS = 2.0


@dataclass(frozen=True)
class CheckResult:
    """The outcome of one check: its name, whether it passed and the numbers behind it."""

    name: str
    passed: bool
    detail: str


@dataclass
class QualityReport:
    """All check results of one run, plus the measurements that are reported but not enforced."""

    hour: str
    results: list[CheckResult] = field(default_factory=list)
    metrics: dict[str, float | None] = field(default_factory=dict)

    @property
    def passed(self) -> bool:
        """True when every check passed."""
        return all(result.passed for result in self.results)

    def summary(self) -> dict:
        """Returns the report as a plain dict for XCom and the task log."""
        return {"hour": self.hour, "passed": self.passed, "metrics": self.metrics,
                "checks": {r.name: {"passed": r.passed, "detail": r.detail} for r in self.results}}


class QualityCheckError(RuntimeError):
    """At least one check failed; carries the report."""

    def __init__(self, report: QualityReport) -> None:
        """Takes the failed report; the message names the failed checks."""
        failed = "; ".join(f"{r.name}: {r.detail}" for r in report.results if not r.passed)
        super().__init__(f"quality_check failed for hour {report.hour}: {failed}")
        self.report = report


class Reconciliation:
    """raw versus clean for one raw hour: distinct (article, LSN) changes in raw = versions in clean
    that arrived with that hour (ingested_hour), wherever their event days put them."""

    def __init__(self, raw: RawChangeWriter, clean: CleanArticlesTable) -> None:
        """Takes raw and clean.articles."""
        self.raw = raw
        self.clean = clean

    def check(self, hour: datetime) -> list[CheckResult]:
        """Compares the hour, and the snapshot whenever raw has one."""
        results = [self._compare(hour_label(hour), self.raw.read_hour(hour).get("articles", []))]
        if self.raw.has_snapshot():
            results.append(self._compare(SNAPSHOT, self.raw.read_snapshot("articles")))
        return results

    def _compare(self, label: str, rows: Sequence[Mapping]) -> CheckResult:
        """Returns the result for one partition label."""
        expected = len({(r["id"], r["_lsn"]) for r in rows if r["_op"] in VERSIONED_OPS})
        actual = self.clean.ingested(label)
        return CheckResult(f"reconciliation[{label}]", expected == actual, f"raw {expected} versions, clean {actual} rows")


class SlotLagCheck:
    """The WAL held back by the slot stays under the limit."""

    def __init__(self, lag: Callable[[], int], limit: int = MAX_SLOT_LAG_BYTES) -> None:
        """Takes a function returning the lag in bytes (ReplicationSlot.lag) and the limit."""
        self.lag = lag
        self.limit = limit

    def check(self) -> CheckResult:
        """Returns whether the current lag is within the limit."""
        lag = self.lag()
        return CheckResult("slot_lag", lag <= self.limit, f"{lag} B held (limit {self.limit} B)")


class AuthorStatsCheck:
    """The day's partition of author_stats covers every active author, once, with valid shares."""

    def __init__(self, clean: CleanArticlesTable, table: AuthorStatsTable) -> None:
        """Takes clean.articles (where the expected authors come from) and the feature table."""
        self.clean = clean
        self.table = table

    def check(self, event_date: str) -> list[CheckResult]:
        """Returns the coverage, uniqueness and shares results for partition event_date; the names
        carry the date, because one run may check several partitions."""
        at = datetime.fromisoformat(event_date).replace(tzinfo=UTC)
        catalog = CleanCatalog(self.clean).attach("features.author_stats", self.table)
        expected = {r["author_id"] for r in catalog.rows(f"""
            SELECT author_id FROM clean.articles WHERE valid_from < $at
            QUALIFY row_number() OVER (PARTITION BY article_id ORDER BY commit_lsn DESC, version_id DESC) = 1
                AND NOT is_deleted AND status = 'published'
                AND published_at >= $at - INTERVAL {WINDOW_DAYS} DAY AND published_at + INTERVAL 24 HOUR < $at
                AND author_id <> $staff""", {"at": at, "staff": STAFF_ID})}
        shares = " + ".join(share_column(c) for c in self.table.classes)
        rows = catalog.rows(f"SELECT author_id, author_articles_30d AS n, {shares} AS total FROM features.author_stats "
                            "WHERE event_date = $d", {"d": event_date})
        authors = [r["author_id"] for r in rows]
        missing = sorted(expected - set(authors))
        bad = [r["author_id"] for r in rows if r["n"] <= 0 or not math.isclose(r["total"], 1.0, abs_tol=1e-9)]
        return [
            CheckResult(f"author_stats_coverage[{event_date}]", not missing,
                        f"{len(expected)} active authors, {len(set(authors))} rows; missing {missing[:3]}"),
            CheckResult(f"author_stats_unique[{event_date}]", len(authors) == len(set(authors)), f"{len(authors)} rows, {len(set(authors))} authors"),
            CheckResult(f"author_stats_shares[{event_date}]", not bad, f"{len(bad)} rows with no articles or shares not summing to 1 {bad[:3]}"),
        ]


class QualityCheck:
    """Runs every check for one run's interval and raises QualityCheckError if any failed."""

    def __init__(self, raw: RawChangeWriter, clean: CleanArticlesTable, author_stats: AuthorStatsTable,
                 lag: Callable[[], int]) -> None:
        """Takes raw, clean.articles, features.author_stats and the slot lag function."""
        self.clean = clean
        self.reconciliation = Reconciliation(raw, clean)
        self.slot_lag = SlotLagCheck(lag)
        self.author_stats = AuthorStatsCheck(clean, author_stats)

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ) -> "QualityCheck":
        """The checks of the real pipeline: bucket lake on MinIO, slot lake_cdc as the role lake_cdc."""
        cdc = PostgresSettings.cdc_from_env(env)
        slot = ReplicationSlot(lambda: psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True))
        classes = SectionMap.load(SECTION_MAP_PATH).classes
        return cls(RawChangeWriter(S3Store.from_env(env)), CleanArticlesTable.from_env(env),
                   AuthorStatsTable.from_env(classes, env), slot.lag)

    def run(self, start: datetime, end: datetime, event_dates: Sequence[str] | None = None) -> QualityReport:
        """Checks the interval [start, end) and the author_stats partitions event_dates that
        build_features wrote (None: the new day, when the interval ends at 00:00 UTC)."""
        report = QualityReport(hour_label(start))
        report.results.extend(self.reconciliation.check(start))
        report.results.append(self.slot_lag.check())
        report.metrics["freshness_hours"] = self.freshness_hours(end)
        if event_dates is None:
            midnight = end.astimezone(UTC).timetz() == time(tzinfo=UTC)
            event_dates = [end.astimezone(UTC).date().isoformat()] if midnight else []
        for event_date in event_dates:
            report.results.extend(self.author_stats.check(event_date))
        report.metrics["author_stats_partitions_checked"] = len(event_dates)
        if not report.passed:
            raise QualityCheckError(report)
        return report

    def freshness_hours(self, end: datetime) -> float | None:
        """Returns hours from the newest committed_at in clean to end (how late the lakehouse is;
        event times of a replay are older by design), or None for an empty table."""
        (row,) = CleanCatalog(self.clean).rows("SELECT max(committed_at) AS newest FROM clean.articles")
        return None if row["newest"] is None else round((end - row["newest"]).total_seconds() / 3600, 2)

