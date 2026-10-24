"""Unit tests of news.quality: reconciliation of raw and clean, slot lag, author_stats coverage and
the run that combines them."""

import dataclasses
from datetime import UTC, date, datetime, timedelta
from pathlib import Path

import pyarrow as pa
import pytest
from cdc_fakes import MemoryStore, article_life
from toy_newsroom import earlier, load, story

from news.cdc.pgoutput import ChangeRecord, PgOutputDecoder
from news.cdc.raw import RawChangeWriter
from news.cdc.transform import CleanArticlesJob
from news.clean import CleanArticlesTable
from news.features.author_stats import (
    AuthorStatsBuilder,
    AuthorStatsTable,
    share_column,
)
from news.quality import (
    MAX_SLOT_LAG_BYTES,
    AuthorStatsCheck,
    QualityCheck,
    QualityCheckError,
    Reconciliation,
    SlotLagCheck,
)
from news.sections import SectionMap

H10 = datetime(2026, 11, 29, 10, tzinfo=UTC)
CLASSES = SectionMap.load().classes


def life() -> list[ChangeRecord]:
    """Returns the recorded I, U, U, D of one article, committed in hour 10."""
    times = [H10 + timedelta(minutes=m) for m in (1, 2, 3, 4)]
    return [dataclasses.replace(r, table="articles") for r in PgOutputDecoder().decode(article_life(*times))]


def loaded_hour(tmp_path: Path) -> tuple[RawChangeWriter, CleanArticlesTable]:
    """Writes hour 10 to raw and runs transform and load: raw and clean agree."""
    store = MemoryStore()
    raw, clean = RawChangeWriter(store), CleanArticlesTable(str(tmp_path / "clean"))
    raw.write_hour(H10, life())
    job = CleanArticlesJob(raw, store, clean)
    job.transform(H10)
    job.load(H10)
    return raw, clean


def toy_tables(tmp_path: Path) -> tuple[CleanArticlesTable, AuthorStatsTable]:
    """Returns the toy clean.articles and an author_stats table built for 29.11."""
    clean = CleanArticlesTable(str(tmp_path / "clean"))
    load(clean, [*earlier(), *story()])
    stats = AuthorStatsTable(CLASSES, str(tmp_path / "author_stats"))
    AuthorStatsBuilder(clean, stats).build(date(2026, 11, 29))
    return clean, stats


def test_reconciliation_passes_when_raw_and_clean_agree(tmp_path: Path) -> None:
    """Four raw changes, four clean versions."""
    (result,) = Reconciliation(*loaded_hour(tmp_path)).check(H10)
    assert result.passed and result.detail == "raw 4 versions, clean 4 rows"


def test_reconciliation_fails_when_a_version_is_lost(tmp_path: Path) -> None:
    """A clean table holding three of the hour's four versions is caught."""
    raw, clean = loaded_hour(tmp_path)
    partial = clean.arrow().to_table().slice(0, 3)
    clean = CleanArticlesTable(str(tmp_path / "partial"))
    clean.add(partial)
    (result,) = Reconciliation(raw, clean).check(H10)
    assert not result.passed and result.detail == "raw 4 versions, clean 3 rows"


def test_slot_lag_over_the_limit_fails() -> None:
    """256 MB passes, one byte more fails."""
    assert SlotLagCheck(lambda: MAX_SLOT_LAG_BYTES).check().passed
    assert not SlotLagCheck(lambda: MAX_SLOT_LAG_BYTES + 1).check().passed


def test_author_stats_of_the_toy_example_pass(tmp_path: Path) -> None:
    """The toy author has one row for 29.11, its shares sum to 1."""
    assert all(r.passed for r in AuthorStatsCheck(*toy_tables(tmp_path)).check("2026-11-29"))


def test_a_missing_author_and_bad_shares_fail(tmp_path: Path) -> None:
    """A partition whose only row has shares that do not sum to 1 is caught; an empty one misses
    the author."""
    clean, stats = toy_tables(tmp_path)
    (row,) = stats.arrow().to_table().to_pylist()
    stats.overwrite("2026-11-29", pa.Table.from_pylist([{**row, share_column("business"): 0.9}], schema=stats.schema))
    results = {r.name: r.passed for r in AuthorStatsCheck(clean, stats).check("2026-11-29")}
    assert results == {"author_stats_coverage[2026-11-29]": True, "author_stats_unique[2026-11-29]": True,
                       "author_stats_shares[2026-11-29]": False}
    stats.overwrite("2026-11-29", stats.schema.empty_table())
    results = {r.name: r.passed for r in AuthorStatsCheck(clean, stats).check("2026-11-29")}
    assert results["author_stats_coverage[2026-11-29]"] is False


def test_run_checks_author_stats_only_at_midnight_and_reports_freshness(tmp_path: Path) -> None:
    """The run of hour 10 checks reconciliation and the slot and reports freshness in hours; the run
    ending at 00:00 adds the author_stats checks; a failing slot raises QualityCheckError."""
    raw, clean = loaded_hour(tmp_path)
    stats = AuthorStatsTable(CLASSES, str(tmp_path / "author_stats"))
    report = QualityCheck(raw, clean, stats, lambda: 0).run(H10, H10 + timedelta(hours=1))
    assert report.passed and [r.name for r in report.results] == ["reconciliation[2026-11-29T10]", "slot_lag"]
    assert report.metrics["freshness_hours"] == pytest.approx(0.93, abs=0.01)
    midnight = QualityCheck(raw, clean, stats, lambda: 0).run(H10.replace(hour=23), H10.replace(day=30, hour=0))
    assert midnight.passed and [r.name for r in midnight.results][-3:] == [
        "author_stats_coverage[2026-11-30]", "author_stats_unique[2026-11-30]", "author_stats_shares[2026-11-30]"]
    written = QualityCheck(raw, clean, stats, lambda: 0).run(H10, H10 + timedelta(hours=1), ["2026-11-27", "2026-11-28"])
    assert written.metrics["author_stats_partitions_checked"] == 2 and len(written.results) == 2 + 6
    with pytest.raises(QualityCheckError, match="slot_lag"):
        QualityCheck(raw, clean, stats, lambda: MAX_SLOT_LAG_BYTES + 1).run(H10, H10 + timedelta(hours=1))
