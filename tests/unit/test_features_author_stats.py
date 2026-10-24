"""Unit tests of news.features.author_stats: the rows of the toy example, idempotent partitions and
the run that writes them."""

from datetime import date
from pathlib import Path

import pyarrow.compute as pc
import pytest
from toy_newsroom import AUTHOR, at, earlier, load, story, version

from news.clean import CleanArticlesTable
from news.features.author_stats import (
    AuthorStatsBuilder,
    AuthorStatsTable,
    author_stats_schema,
    share_column,
)
from news.sections import SectionMap

CLASSES = SectionMap.load().classes


def builder(tmp_path: Path, rows: list[dict]) -> AuthorStatsBuilder:
    """Returns a builder over a local clean.articles holding rows and a local author_stats."""
    clean = CleanArticlesTable(str(tmp_path / "clean"))
    load(clean, rows)
    return AuthorStatsBuilder(clean, AuthorStatsTable(CLASSES, str(tmp_path / "author_stats")))


def shares(row: dict) -> dict[str, float]:
    """Returns the non-zero class shares of a row, rounded to 2 digits."""
    return {c: round(row[share_column(c)], 2) for c in CLASSES if row[share_column(c)]}


def test_the_toy_author_over_three_days(tmp_path: Path) -> None:
    """27.11 and 28.11: the 4 earlier articles (A and B are not final before 28.11 11:47 and
    15:30); 29.11: plus A as politics and B as screen, their final labels. The first sections
    business and arts never count."""
    stats = builder(tmp_path, [*earlier(), *story()])
    days = {d: stats.rows(date(2026, 11, d)).to_pylist() for d in (27, 28, 29)}
    assert {d: [(r["author_id"], r["author_articles_30d"]) for r in rows] for d, rows in days.items()} == {
        27: [(AUTHOR, 4)], 28: [(AUTHOR, 4)], 29: [(AUTHOR, 6)]}
    assert shares(days[27][0]) == {"business": 0.75, "politics": 0.25}
    assert shares(days[28][0]) == {"business": 0.75, "politics": 0.25}
    assert shares(days[29][0]) == {"business": 0.5, "politics": 0.33, "screen": 0.17}
    assert days[29][0]["event_timestamp"] == at(29) and days[29][0]["feature_version"] == "v2"


def test_a_rerun_overwrites_the_same_partition(tmp_path: Path) -> None:
    """build twice for the same day: one partition, the same row count."""
    stats = builder(tmp_path, [*earlier(), *story()])
    assert stats.build(date(2026, 11, 28))["authors"] == 1
    assert stats.build(date(2026, 11, 28))["authors"] == 1
    assert stats.table.partitions() == {"2026-11-28"} and stats.table.count() == 1


def test_a_day_without_labels_writes_an_empty_partition(tmp_path: Path) -> None:
    """Before any publication there is no author row, and the partition is still replaced."""
    stats = builder(tmp_path, earlier())
    assert stats.build(date(2026, 11, 1))["authors"] == 0 and stats.table.count("2026-11-01") == 0


def test_the_window_is_30_days_and_deleted_articles_do_not_count(tmp_path: Path) -> None:
    """An article first published 31 days before event_timestamp is out; one deleted before it too."""
    old = version("old/9", 9, "S", at(20, 9), "published", "sport", published_at=at(28, 9, month=10), hour="snapshot")
    gone = version("old/1", 60, "D", at(26, 9), "published", "business", at(11, 9))
    (row,) = builder(tmp_path, [*earlier(), old, gone]).rows(date(2026, 11, 28)).to_pylist()
    assert row["author_articles_30d"] == 3 and shares(row) == {"business": 0.67, "politics": 0.33}


def test_staff_gets_no_row(tmp_path: Path) -> None:
    """Articles without a Guardian contributor (author staff) count for nobody: no staff row, and the
    real author's row is unchanged."""
    unsigned = version("x/2026/nov/20/unsigned", 70, "U", at(20, 9), "published", "sport", at(20, 9), author="staff")
    rows = builder(tmp_path, [*earlier(), unsigned]).rows(date(2026, 11, 27)).to_pylist()
    assert [(r["author_id"], r["author_articles_30d"]) for r in rows] == [(AUTHOR, 4)]


def days(first: int, last: int) -> list[str]:
    """Returns the November dates first..last as partition values."""
    return [f"2026-11-{d:02d}" for d in range(first, last + 1)]


def test_a_run_fills_the_missing_days_then_only_midnight_adds_one(tmp_path: Path) -> None:
    """The first run (10:00-11:00 on 28.11) writes every day from the day after the first final
    label known to clean (the snapshot rows of 20.11, later than their final_at) to 28.11; a rerun finds nothing new; the run ending at 00:00 adds 29.11. No
    partition after the end of the interval is written."""
    stats = builder(tmp_path, [*earlier(), *story()])
    assert stats.for_interval(at(28, 10), at(28, 11))["event_dates"] == days(21, 28)
    assert "skipped" in stats.for_interval(at(28, 10), at(28, 11))
    assert stats.for_interval(at(28, 23), at(29))["event_dates"] == ["2026-11-29"]
    assert stats.table.partitions() == set(days(21, 29))


def test_a_late_label_rewrites_the_past_days_it_touches(tmp_path: Path) -> None:
    """A replayed article published at Guardian time 25.11 09:00 (final 26.11 09:00) arrives with the
    raw hour of 28.11 15:00: that run rewrites 27.11-28.11 (the days after final_at, up to the end
    of the interval); 26.11 stays as it was."""
    stats = builder(tmp_path, earlier())
    stats.for_interval(at(28, 10), at(28, 11))
    before = stats.rows(date(2026, 11, 26)).to_pylist()
    late = version("sport/2026/nov/25/late", 300, "U", at(25, 9), "published", "sport", published_at=at(25, 9),
                   hour="2026-11-28T15")
    load(stats.clean, [late])
    assert stats.for_interval(at(28, 15), at(28, 16))["event_dates"] == days(27, 28)
    (row,) = stats.table.arrow().to_table(filter=pc.field("event_date") == "2026-11-27").to_pylist()
    assert row["author_articles_30d"] == 5 and shares(row)["sport"] == 0.2
    (old,) = stats.table.arrow().to_table(filter=pc.field("event_date") == "2026-11-26").to_pylist()
    assert old["author_articles_30d"] == before[0]["author_articles_30d"] == 4


def test_several_days_in_one_query_equal_one_day_at_a_time(tmp_path: Path) -> None:
    """rows_for(27, 28, 29) gives the same rows as three calls of rows."""
    stats = builder(tmp_path, [*earlier(), *story()])
    together = stats.rows_for([date(2026, 11, d) for d in (27, 28, 29)]).to_pylist()
    apart = [r for d in (27, 28, 29) for r in stats.rows(date(2026, 11, d)).to_pylist()]
    assert together == apart


def test_the_schema_has_one_share_column_per_class() -> None:
    """9 classes give 9 share columns; a dash in a class name becomes an underscore."""
    names = author_stats_schema(CLASSES).names
    assert len([n for n in names if n.startswith("author_class_share_30d_")]) == 9
    assert "author_class_share_30d_science_tech" in names
    with pytest.raises(ValueError):
        share_column("sport; DROP TABLE x")
