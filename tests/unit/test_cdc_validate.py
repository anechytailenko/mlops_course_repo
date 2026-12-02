"""Unit tests of news.cdc.validate (the quality gate) and news.cdc.demo (the batch that must fail)."""

import dataclasses
from datetime import UTC, datetime, timedelta

import pytest
from cdc_fakes import FakeSlot, FakeSnapshot, MemoryStore, article_life

from news.cdc.demo import DEMO_HOUR, DEMO_PREFIX, BadBatch
from news.cdc.extract import CdcExtractor
from news.cdc.raw import RawChangeWriter
from news.cdc.validate import (
    ChangeValidator,
    ContinuityCheck,
    QualityGateError,
    SchemaCheck,
    validate_hour,
)

H10 = datetime(2026, 11, 29, 10, tzinfo=UTC)


def article(lsn: str, op: str = "U", version: str = "1", **changes: str | None) -> dict:
    """Returns one valid raw row of articles; keyword arguments override columns."""
    row = {"_lsn": lsn, "_op": op, "id": "world/2026/nov/29/a", "author_id": "profile/a", "status": "draft",
           "headline": "h", "standfirst": "", "body": "b", "suggested_section": None, "suggestion_model_version": None,
           "suggestion_shown": None, "suggested_at": None, "section_id": None, "published_by": None, "published_at": None,
           "lock_version": version, "created_at": "2026-11-29 10:00:00+00", "updated_at": "2026-11-29 10:00:00.5+00", "replayed": "f"}
    return {**row, **changes}


def test_the_real_article_life_passes() -> None:
    """The recorded I, U, U, D of one article, extracted to raw, has no bad row."""
    store = MemoryStore()
    times = [H10 + timedelta(minutes=m) for m in (1, 2, 3, 4)]
    CdcExtractor(FakeSlot(article_life(*times)), RawChangeWriter(store), FakeSnapshot()).run(H10, H10 + timedelta(hours=1))
    report = validate_hour(RawChangeWriter(store), ChangeValidator(), H10)
    assert (report.rows, report.bad, report.warnings) == (4, 0, [])


@pytest.mark.parametrize(
    ("row", "reason"),
    [
        (article("0/1", published_at="yesterday"), "published_at='yesterday' is not its type"),
        (article("0/1", version="two"), "lock_version='two' is not its type"),
        (article("0/1", suggestion_shown="yes"), "suggestion_shown='yes' is not its type"),
        (article("0/1", status="archived"), "status='archived' is not its type"),
        (article("0/1", created_at="2026-11-29 10:00:00"), "created_at="),
        (article("0/1", author_id=None), "author_id is NULL"),
        (article("0/1", op="X"), "op 'X'"),
    ],
)
def test_schema_rejects_a_value_transform_could_not_cast(row: dict, reason: str) -> None:
    """A wrong type, an unknown enum value, a time without offset, a NULL key or an unknown op."""
    (why,) = SchemaCheck().problems("articles", [row]).values()
    assert reason in why


def test_a_missing_column_makes_every_row_bad_and_a_new_one_only_warns() -> None:
    """A renamed column breaks the contract for the whole file; an added one is reported only."""
    rows = [{k: v for k, v in article(f"0/{i}").items() if k != "published_at"} | {"publish_time": None} for i in range(3)]
    report = ChangeValidator().check("h", {"articles": rows})
    assert report.bad == 3 and report.by_check == {"schema": 3}
    assert report.warnings == ["articles: new columns publish_time"] and "missing column published_at" in report.examples[0]


def test_a_delete_with_nulls_is_fine_and_unknown_tables_are_not_checked() -> None:
    """Optional columns may be NULL; a table outside the contract has no rules."""
    assert ChangeValidator().check("h", {"articles": [article("0/1", op="D")], "audit": [{"x": "1"}]}).bad == 0


def test_continuity_accepts_steps_of_zero_and_one_in_lsn_order() -> None:
    """Insert at 1, suggestion keeps it, edit +1, publication +1, delete keeps it; rows given out of
    order are sorted by numeric LSN (0/A after 0/9)."""
    rows = [article("0/A", "D", "3"), article("0/1", "I", "1"), article("0/2", "U", "1"), article("0/3", "U", "2"), article("0/9", "U", "3")]
    assert ContinuityCheck().problems("articles", rows) == {}


@pytest.mark.parametrize(
    ("versions", "reason"),
    [(["1", "3"], "lock_version 1 -> 3: a lost change"), (["1", "2", "1"], "lock_version 2 -> 1: went back")],
)
def test_continuity_finds_a_lost_or_replayed_change(versions: list[str], reason: str) -> None:
    """A jump of 2 means a version is missing; a fall means a change came twice or out of order."""
    rows = [article(f"0/{i + 1}", "I" if i == 0 else "U", v) for i, v in enumerate(versions)]
    (why,) = ContinuityCheck().problems("articles", rows).values()
    assert why == reason


def test_an_insert_must_start_at_version_one() -> None:
    """An INSERT at version 2 means the article's history did not start in this pipeline."""
    assert ContinuityCheck().problems("articles", [article("0/1", "I", "2")]) == {0: "insert with lock_version 2"}


def test_articles_are_checked_separately() -> None:
    """Two articles interleaved in the WAL each keep their own sequence."""
    rows = [article("0/1", "I", "1"), article("0/2", "I", "1", id="b"), article("0/3", "U", "2"), article("0/4", "U", "2", id="b")]
    assert ContinuityCheck().problems("articles", rows) == {}


def test_the_threshold_is_five_percent() -> None:
    """1 bad row of 20 (5%) passes; 2 of 20 fail."""
    good = [article(f"0/{i + 1}", "I", "1", id=f"a{i}") for i in range(19)]
    assert ChangeValidator().check("h", {"articles": [*good, article("0/99", status="x")]}).passed
    assert not ChangeValidator().check("h", {"articles": [*good[:18], article("0/98", status="x"), article("0/99", status="x")]}).passed


def test_the_demo_batch_fails_the_gate_on_both_checks() -> None:
    """make cdc-gate-demo: 2 lost changes and 2 users with a renamed column, 4 of 22 rows bad."""
    store = MemoryStore()
    assert BadBatch(store).write() == "2026-11-28T12"
    with pytest.raises(QualityGateError) as failed:
        validate_hour(RawChangeWriter(store, DEMO_PREFIX), ChangeValidator(), DEMO_HOUR)
    report = failed.value.report
    assert (report.rows, report.bad, report.by_check) == (22, 4, {"continuity": 2, "schema": 2})
    assert report.warnings == ["users: new columns user_role"]
    assert "18.2% > 5%" in str(failed.value)
    assert not store.keys("raw/newsroom/")


def test_a_stale_demo_batch_is_replaced() -> None:
    """A batch an older contract left behind (no column replayed) is rewritten, so the gate still
    finds exactly the 4 planned bad rows; the real raw prefix is untouched."""
    store = MemoryStore()
    stale = [dataclasses.replace(r, row={k: v for k, v in r.row.items() if k != "replayed"}) for r in BadBatch(store).records()]
    RawChangeWriter(store, DEMO_PREFIX).write_hour(DEMO_HOUR, stale)
    BadBatch(store).write()
    with pytest.raises(QualityGateError) as failed:
        validate_hour(RawChangeWriter(store, DEMO_PREFIX), ChangeValidator(), DEMO_HOUR)
    assert failed.value.report.bad == 4 and not store.keys("raw/newsroom/")


def test_an_hour_extract_has_not_written_is_an_error() -> None:
    """validate never passes an hour that is not in raw."""
    with pytest.raises(LookupError):
        validate_hour(RawChangeWriter(MemoryStore()), ChangeValidator(), H10)


def test_a_delete_of_users_carries_only_its_key() -> None:
    """users has REPLICA IDENTITY DEFAULT: its DELETE has the id and NULLs (seen live on 2026-11-30);
    a DELETE without the id, or an INSERT with NULLs, is still bad."""
    user = {"_lsn": "0/1", "id": "profile/donna-lu", "name": None, "role": None, "created_at": None}
    assert SchemaCheck().problems("users", [{**user, "_op": "D"}]) == {}
    assert SchemaCheck().problems("users", [{**user, "_op": "D", "id": None}]) == {0: "id is NULL"}
    assert SchemaCheck().problems("users", [{**user, "_op": "I"}]) == {0: "name is NULL; role is NULL; created_at is NULL"}
    assert SchemaCheck().problems("articles", [article("0/1", op="D", author_id=None)]) == {0: "author_id is NULL"}
