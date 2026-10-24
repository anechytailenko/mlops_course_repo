"""Unit tests of news.cdc.extract and news.cdc.raw: hours written once, the slot advanced only after
the whole batch is in raw, later transactions kept. No server: fakes from cdc_fakes."""

import io
from datetime import UTC, datetime, timedelta

import pyarrow.parquet as pq
import pytest
from cdc_fakes import FIXTURE, FakeSlot, FakeSnapshot, MemoryStore, article_life

from news.cdc.extract import CdcExtractor, SlotLostError
from news.cdc.raw import RawChangeWriter

TABLE = FIXTURE["table"]
H10 = datetime(2026, 11, 29, 10, tzinfo=UTC)
H11 = H10 + timedelta(hours=1)
H12 = H11 + timedelta(hours=1)


def at(hour: datetime, minute: int) -> datetime:
    """Returns hour:minute."""
    return hour + timedelta(minutes=minute)


def extractor(messages: list, slot_exists: bool = True) -> tuple[CdcExtractor, FakeSlot, MemoryStore, FakeSnapshot]:
    """Returns an extractor over fakes and the fakes themselves."""
    slot, store, snapshot = FakeSlot(messages, slot_exists), MemoryStore(), FakeSnapshot()
    return CdcExtractor(slot, RawChangeWriter(store), snapshot), slot, store, snapshot


def read(store: MemoryStore, key: str) -> list[dict]:
    """Reads a Parquet object of the store as rows."""
    return pq.read_table(io.BytesIO(store.objects[key])).to_pylist()


def test_the_hour_lands_in_raw_and_the_slot_moves_past_it() -> None:
    """Four transactions in 10:00–11:00: one Parquet file of four changes, a manifest, the snapshot,
    and the slot advanced to the end of the last transaction."""
    messages = article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50))
    extract, slot, store, snapshot = extractor(messages)
    report = extract.run(H10, H11)
    raw = RawChangeWriter(store)
    rows = read(store, raw.changes_key(TABLE, H10))
    assert [r["_op"] for r in rows] == ["I", "U", "U", "D"]
    assert rows[2]["status"] == "published" and len(rows[2]["body"]) > 2000 and rows[2]["_unchanged"] == ["body"]
    assert raw.manifest(H10)["tables"] == {TABLE: {"rows": 4, "first_lsn": rows[0]["_lsn"], "last_lsn": rows[3]["_lsn"]}}
    assert slot.advances == [messages[-1].lsn] and slot.peek() == []
    assert report.hours_written == {"2026-11-29T10": 4} and report.snapshot_rows == 1 and snapshot.taken == 1


def test_rerun_of_the_hour_reads_nothing_and_writes_nothing() -> None:
    """The manifest exists: the slot is not read, no object changes (raw is written once)."""
    extract, slot, store, _ = extractor(article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50)))
    extract.run(H10, H11)
    before = dict(store.objects)
    slot.messages = article_life(at(H10, 5), at(H10, 6), at(H10, 7), at(H10, 8))
    slot.confirmed = type(slot.confirmed)(0)
    report = extract.run(H10, H11)
    assert report.skipped and store.objects == before and len(slot.advances) == 1


def test_changes_after_the_interval_stay_in_the_slot() -> None:
    """Run 10:00–11:00 takes the two transactions of 10:xx and leaves the two of 11:xx; the next run
    takes those. Each hour has its own file; the slot moves twice."""
    messages = article_life(at(H10, 2), at(H10, 3), at(H11, 47), at(H11, 50))
    extract, slot, store, _ = extractor(messages)
    first = extract.run(H10, H11)
    assert first.hours_written == {"2026-11-29T10": 2} and first.pending_after == 2
    assert [m.kind for m in slot.peek()] == ["B", "R", "U", "C", "B", "D", "C"]
    second = extract.run(H11, H12)
    raw = RawChangeWriter(store)
    assert second.hours_written == {"2026-11-29T11": 2}
    assert [r["_op"] for r in read(store, raw.changes_key(TABLE, H11))] == ["U", "D"]
    assert slot.peek() == [] and len(slot.advances) == 2


def test_an_hour_without_changes_gets_an_empty_manifest_and_the_slot_stays() -> None:
    """Nothing committed before 10:00: manifest with 0 rows, no Parquet file, no advance."""
    extract, slot, store, _ = extractor(article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50)))
    report = extract.run(H10 - timedelta(hours=1), H10)
    raw = RawChangeWriter(store)
    assert raw.manifest(H10 - timedelta(hours=1))["rows"] == 0 and raw.manifest(H10 - timedelta(hours=1))["end_lsn"] is None
    assert not store.keys(f"{raw.prefix}/{TABLE}/") and slot.advances == [] and report.pending_after == 4


def test_with_nothing_pending_the_slot_moves_to_the_current_wal_position() -> None:
    """WAL is shared by every database of the server (Airflow writes all the time): when no change
    of newsroom is waiting, the slot still moves to the position read before peek, so the server can
    recycle that WAL instead of keeping it for the slot."""
    from news.cdc.lsn import Lsn

    extract, slot, _, _ = extractor([])
    slot.current = Lsn.parse("0/B0000000")
    assert extract.run(H10, H11).advanced_to == "0/B0000000" and slot.confirmed == slot.current


def test_a_transaction_committed_after_the_wal_position_waits_for_the_next_run() -> None:
    """peek stops at the position read first; a commit after it is not seen, and the slot is moved
    only to that position, so the commit is read by the next run."""
    messages = article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50))
    extract, slot, _, _ = extractor(messages)
    slot.current = messages[6].lsn
    extract.run(H10, H11)
    assert slot.confirmed == messages[6].lsn and [m.kind for m in slot.peek()][-3:] == ["B", "D", "C"]


def test_a_late_run_writes_the_earlier_hour_it_finds_in_the_slot() -> None:
    """The run of 10:00 failed; the run of 11:00 finds 10:xx changes in the slot and writes them to
    hour 10 (their commit hour), plus its own empty hour, then advances once."""
    extract, slot, _, _ = extractor(article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50)))
    report = extract.run(H11, H12)
    assert report.hours_written == {"2026-11-29T10": 4, "2026-11-29T11": 0}
    assert len(slot.advances) == 1
    assert extract.run(H10, H11).skipped


def test_a_crash_before_advance_keeps_raw_and_only_moves_the_slot() -> None:
    """Raw of 10:00 is written but the slot was not advanced: the next run of 11:00 does not
    rewrite hour 10, writes its own hour and advances past both."""
    messages = article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50))
    extract, slot, store, _ = extractor(messages)
    extract.run(H10, H11)
    slot.confirmed = type(slot.confirmed)(0)
    before = {k: v for k, v in store.objects.items() if "T10" in k}
    report = extract.run(H11, H12)
    assert report.hours_written == {"2026-11-29T11": 0}
    assert {k: v for k, v in store.objects.items() if "T10" in k} == before
    assert slot.peek() == []


def test_the_snapshot_is_taken_once_as_version_zero() -> None:
    """The first run writes each table's rows with op S and the snapshot's LSN; later runs do not."""
    extract, _, store, snapshot = extractor(article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50)))
    extract.run(H10, H11)
    extract.run(H11, H12)
    raw = RawChangeWriter(store)
    (row,) = read(store, raw.snapshot_key("sections"))
    assert (row["_op"], row["_lsn"], row["id"]) == ("S", "0/AF000000", "society")
    assert read(store, raw.snapshot_key("articles")) == [] and snapshot.taken == 1


def test_a_lost_slot_with_history_in_raw_stops_the_run() -> None:
    """If the slot is gone while raw has a snapshot, the WAL in between is lost: SlotLostError,
    nothing written, rather than a silent gap."""
    extract, slot, store, _ = extractor(article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50)))
    extract.run(H10, H11)
    slot.exists = False
    before = dict(store.objects)
    with pytest.raises(SlotLostError):
        extract.run(H11, H12)
    assert store.objects == before


@pytest.mark.parametrize(
    ("start", "end"),
    [(None, None), (H10, H10), (H10 + timedelta(minutes=5), H11 + timedelta(minutes=5)), (H10.replace(tzinfo=None), H11.replace(tzinfo=None))],
)
def test_only_a_one_hour_utc_interval_is_accepted(start: datetime | None, end: datetime | None) -> None:
    """A manual run without a data interval, a zero-length or unaligned interval, or naive times
    raise ValueError before anything is read."""
    extract, slot, store, _ = extractor([])
    with pytest.raises(ValueError):
        extract.run(start, end)
    assert store.objects == {} and slot.advances == []


def test_raw_cli_lists_hours_and_shows_one() -> None:
    """make cdc-raw lists the manifests with counts; HOUR= shows the hour's changes in order."""
    from news.cdc.__main__ import RawCli

    extract, _, store, _ = extractor(article_life(at(H10, 2), at(H10, 3), at(H10, 47), at(H10, 50)))
    extract.run(H10, H11)
    out = io.StringIO()
    cli = RawCli(RawChangeWriter(store), out=out)
    cli.show(None)
    assert out.getvalue().splitlines()[0].split() == ["hour=2026-11-29T10", f"{TABLE}=4"]
    out.truncate(0)
    out.seek(0)
    cli.show("2026-11-29T10")
    assert [line.split()[1] for line in out.getvalue().splitlines()] == ["I", "U", "U", "D"]
