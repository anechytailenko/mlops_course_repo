"""Unit tests of news.cdc.transform and news.clean: typed versions on two clocks (event time from
updated_at, commit time from the WAL), merge into a local Delta table partitioned by event day, the
initial snapshot as version 0 and the history of an article in clean.articles.

The recorded article life has event times of 2026-10-02 (10:02 draft, 10:02:04 suggestion, 11:47
publication); the tests commit it on 2026-11-29, as a replay would."""

import dataclasses
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest
from cdc_fakes import MemoryStore, article_life

from news.cdc.lsn import Lsn
from news.cdc.pgoutput import ChangeRecord, PgOutputDecoder
from news.cdc.raw import RawChangeWriter, SnapshotRows
from news.cdc.transform import ArticleVersions, CleanArticlesJob
from news.clean import ARTICLES_SCHEMA, SNAPSHOT, CleanArticlesTable, CleanCatalog

H10 = datetime(2026, 11, 29, 10, tzinfo=UTC)
H11 = H10 + timedelta(hours=1)
EVENTS = [datetime(2026, 10, 2, 10, 2, tzinfo=UTC), datetime(2026, 10, 2, 10, 2, 4, tzinfo=UTC),
          datetime(2026, 10, 2, 11, 47, tzinfo=UTC)]


def at(hour: datetime, minute: int) -> datetime:
    """Returns hour:minute."""
    return hour + timedelta(minutes=minute)


def life(*times: datetime) -> list[ChangeRecord]:
    """Returns the recorded I, U, U, D of one article as changes of the table articles."""
    return [dataclasses.replace(r, table="articles") for r in PgOutputDecoder().decode(article_life(*times))]


def job(tmp_path: Path) -> tuple[CleanArticlesJob, RawChangeWriter, CleanArticlesTable]:
    """Returns a job over an in-memory store and a Delta table in tmp_path."""
    store = MemoryStore()
    raw, table = RawChangeWriter(store), CleanArticlesTable(str(tmp_path / "clean_articles"))
    return CleanArticlesJob(raw, store, table), raw, table


def test_versions_are_typed_and_ordered() -> None:
    """Four changes give four versions: ints, bools and times typed, the D marked deleted, the
    published version with its section and time."""
    records = life(at(H10, 1), at(H10, 2), at(H10, 3), at(H10, 4))
    store = MemoryStore()
    RawChangeWriter(store).write_hour(H10, records)
    rows = RawChangeWriter(store).read_hour(H10)["articles"]
    versions = ArticleVersions().build(rows, "2026-11-29T10").to_pylist()
    assert [(v["op"], v["status"], v["lock_version"], v["is_deleted"]) for v in versions] == [
        ("I", "draft", 1, False), ("U", "draft", 2, False), ("U", "published", 3, False), ("D", "published", 3, True)]
    assert versions[2]["published_at"] == datetime(2026, 10, 2, 11, 47, tzinfo=UTC) and versions[2]["suggestion_shown"] is True
    assert versions[0]["version_id"] == Lsn.parse(versions[0]["lsn"]).value
    assert len(versions[2]["body"]) > 2000


def test_valid_from_is_the_event_time_and_a_delete_happens_at_its_commit() -> None:
    """I, U, U carry the updated_at of their rows (October) and land on 2026-10-02; the D carries the
    old row, so it takes its commit time (November). committed_at is always the commit."""
    commits = [at(H10, 1), at(H10, 2), at(H10, 3), at(H10, 4)]
    store = MemoryStore()
    RawChangeWriter(store).write_hour(H10, life(*commits))
    versions = ArticleVersions().build(RawChangeWriter(store).read_hour(H10)["articles"], "2026-11-29T10").to_pylist()
    assert [v["valid_from"] for v in versions] == [*EVENTS, at(H10, 4)]
    assert [v["committed_at"] for v in versions] == commits
    assert [v["event_date"] for v in versions] == ["2026-10-02"] * 3 + ["2026-11-29"]
    assert {v["ingested_hour"] for v in versions} == {"2026-11-29T10"} and versions[0]["replayed"] is False


def test_a_change_seen_twice_is_one_version_and_truncate_is_left_out() -> None:
    """Dedup by (article_id, version_id); a T row has no article."""
    row = {"_lsn": "0/10", "_end_lsn": "0/20", "_commit_ts": H10, "_op": "I", "id": "a", "lock_version": "1"}
    table = ArticleVersions().build([row, dict(row), {**row, "_op": "T", "id": None}], "h")
    assert table.num_rows == 1 and table.schema == ARTICLES_SCHEMA


def test_load_merges_and_a_rerun_inserts_nothing(tmp_path: Path) -> None:
    """transform + load twice: 4 versions inserted, then 0; the table has 4 rows, not 8, in the
    partitions of their event days; all of them arrived with hour 10."""
    clean, raw, table = job(tmp_path)
    raw.write_hour(H10, life(at(H10, 1), at(H10, 2), at(H10, 3), at(H10, 4)))
    assert clean.transform(H10).partitions == {"2026-11-29T10": 4}
    assert clean.load(H10).partitions == {"2026-11-29T10": 4}
    assert clean.transform(H10).partitions == {"2026-11-29T10": 4}
    assert clean.load(H10).partitions == {"2026-11-29T10": 0}
    assert table.count() == 4 and table.partitions() == {"2026-10-02", "2026-11-29"}
    assert table.ingested("2026-11-29T10") == 4


def test_an_empty_hour_inserts_nothing(tmp_path: Path) -> None:
    """An hour without changes stages an empty file and adds no row."""
    clean, raw, table = job(tmp_path)
    raw.write_hour(H10, [])
    clean.transform(H10)
    assert clean.load(H10).partitions == {"2026-11-29T10": 0} and table.count() == 0


def test_three_changes_of_one_hour_are_three_versions_with_valid_to(tmp_path: Path) -> None:
    """Published at 10:05, edited at 10:20 and 10:40, all committed in hour 10: three rows; valid_to
    of each is the valid_from of the next, the last is the current state (no valid_to)."""
    table = CleanArticlesTable(str(tmp_path / "clean_articles"))
    base = {"id": "a/2026/nov/29/x", "author_id": "profile/a", "status": "published", "section_id": "society",
            "published_by": "admin", "published_at": "2026-11-29 10:05:00+00", "created_at": "2026-11-29 09:00:00+00",
            "replayed": "f"}
    rows = [{**base, "_lsn": f"0/{lsn:X}", "_end_lsn": f"0/{lsn + 1:X}", "_commit_ts": at(H10, minute), "_op": "U",
             "lock_version": str(version), "updated_at": f"2026-11-29 10:{minute:02d}:00+00"}
            for lsn, minute, version in ((16, 5, 2), (32, 20, 3), (48, 40, 4))]
    table.add(ArticleVersions().build(rows, "2026-11-29T10"))
    history = CleanCatalog(table).history("a/2026/nov/29/x")
    assert [(v["valid_from"], v["valid_to"]) for v in history] == [
        (at(H10, 5), at(H10, 20)), (at(H10, 20), at(H10, 40)), (at(H10, 40), None)]


def test_the_snapshot_becomes_version_zero_once(tmp_path: Path) -> None:
    """Rows from before the slot go to partition snapshot on the first run only."""
    clean, raw, table = job(tmp_path)
    raw.write_snapshot(SnapshotRows(Lsn.parse("0/1"), at(H10, 0), {"articles": [
        {"id": "old", "author_id": "profile/a", "status": "published", "headline": "h", "standfirst": "", "body": "b",
         "section_id": "society", "lock_version": "4", "created_at": "2026-10-01 09:00:00+00", "updated_at": "2026-10-01 09:00:00+00"}]}))
    raw.write_hour(H10, [])
    raw.write_hour(H11, [])
    assert clean.transform(H10).partitions == {"2026-11-29T10": 0, SNAPSHOT: 1}
    clean.load(H10)
    assert clean.transform(H11).partitions == {"2026-11-29T11": 0}
    (only,) = CleanCatalog(table).history("old")
    assert (only["op"], only["ingested_hour"], only["event_date"]) == ("S", SNAPSHOT, "2026-10-01")
    assert only["valid_from"] == datetime(2026, 10, 1, 9, tzinfo=UTC) and only["committed_at"] == at(H10, 0)


def test_history_orders_versions_across_hours(tmp_path: Path) -> None:
    """Two versions in hour 10, two in hour 11: the history lists all four in commit order across
    hours and event days; the last one is the delete."""
    clean, raw, table = job(tmp_path)
    records = life(at(H10, 2), at(H10, 3), at(H11, 47), at(H11, 50))
    raw.write_hour(H10, records[:2])
    raw.write_hour(H11, records[2:])
    for hour in (H10, H11):
        clean.transform(hour)
        clean.load(hour)
    history = CleanCatalog(table).history(records[0].row["id"])
    assert [v["ingested_hour"] for v in history] == ["2026-11-29T10", "2026-11-29T10", "2026-11-29T11", "2026-11-29T11"]
    assert [v["valid_from"] for v in history] == [*EVENTS, at(H11, 50)]
    assert [v["is_deleted"] for v in history] == [False, False, False, True]


def test_an_empty_table_gives_an_empty_view(tmp_path: Path) -> None:
    """Before the first load clean.articles exists with no rows."""
    assert CleanCatalog(CleanArticlesTable(str(tmp_path / "none"))).rows("SELECT count(*) AS n FROM clean.articles") == [{"n": 0}]


def test_load_needs_transform(tmp_path: Path) -> None:
    """load without staged versions is an error."""
    clean, raw, _ = job(tmp_path)
    raw.write_hour(H10, [])
    with pytest.raises(LookupError):
        clean.load(H10)


def test_history_cli_marks_the_current_version(tmp_path: Path) -> None:
    """make lake-history prints the versions in order; the last one carries * and 'deleted'."""
    import io

    from news.cdc.__main__ import CleanCli

    clean, raw, table = job(tmp_path)
    records = life(at(H10, 1), at(H10, 2), at(H10, 3), at(H10, 4))
    raw.write_hour(H10, records)
    clean.transform(H10)
    clean.load(H10)
    out = io.StringIO()
    CleanCli(CleanCatalog(table), out).history(records[0].row["id"])
    lines = out.getvalue().splitlines()
    assert len(lines) == 4 and lines[-1].startswith("*") and lines[-1].endswith("deleted")
    assert not any(line.startswith("*") for line in lines[:-1])
