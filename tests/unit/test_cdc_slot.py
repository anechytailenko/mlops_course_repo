"""Unit tests of news.cdc.slot against a fake PostgreSQL that keeps one slot and its messages in memory."""

import io
from typing import Self

import pytest

from news.cdc.__main__ import SlotCli
from news.cdc.lsn import Lsn
from news.cdc.slot import ReplicationSlot, SlotMissingError

BATCH = [("0/100", "750", b"B..."), ("0/100", "750", b"R..."), ("0/120", "750", b"U..."), ("0/150", "750", b"C...")]


class FakePostgres:
    """Answers the SQL of ReplicationSlot: pg_replication_slots, create, peek, advance, drop.
    Pending messages are those after the slot's confirmed position; it records every statement."""

    def __init__(self, messages: list[tuple[str, str, bytes]], current: str = "0/200") -> None:
        """Takes the WAL messages (lsn, xid, bytes) and the current WAL position."""
        self.messages = messages
        self.current = Lsn.parse(current)
        self.slot: Lsn | None = None
        self.sent: list[tuple[str, tuple]] = []

    def connect(self) -> "FakePostgres":
        """Plays the connection factory: the fake is its own connection."""
        return self

    def __enter__(self) -> Self:
        """Opens the fake connection."""
        return self

    def __exit__(self, *exc: object) -> None:
        """Closes the fake connection."""

    def execute(self, query: str, params: tuple = ()) -> "FakePostgres":
        """Records the statement and prepares the rows it returns."""
        self.sent.append((query, params))
        if "FROM pg_replication_slots" in query:
            self.rows = [] if self.slot is None else [
                ("lake_cdc", "pgoutput", "newsroom", False, str(self.slot), "reserved", self.current - self.slot)
            ]
        elif "pg_create_logical_replication_slot" in query:
            self.slot = self.current
            self.rows = [("lake_cdc", str(self.current))]
        elif "pg_logical_slot_peek_binary_changes" in query:
            self.rows = [m for m in self.messages if self.slot < Lsn.parse(m[0])]
        elif "pg_replication_slot_advance" in query:
            self.slot = Lsn.parse(params[1])
            self.rows = [(params[1],)]
        elif "pg_drop_replication_slot" in query:
            self.slot = None
            self.rows = []
        return self

    def fetchone(self) -> tuple | None:
        """Returns the first prepared row."""
        return self.rows[0] if self.rows else None

    def fetchall(self) -> list[tuple]:
        """Returns all prepared rows."""
        return self.rows


def slot_with(messages: list[tuple[str, str, bytes]], start: str | None = "0/0") -> tuple[ReplicationSlot, FakePostgres]:
    """Returns a slot over a fake server whose slot sits at start (None: no slot yet)."""
    fake = FakePostgres(messages)
    fake.slot = Lsn.parse(start) if start else None
    return ReplicationSlot(fake.connect), fake


def test_create_is_idempotent() -> None:
    """The first create makes the slot with pgoutput; the second finds it and creates nothing."""
    slot, fake = slot_with([], start=None)
    assert slot.create() is True
    assert slot.create() is False
    creates = [q for q, _ in fake.sent if "pg_create_logical_replication_slot" in q]
    assert len(creates) == 1 and "'pgoutput'" in creates[0]


def test_peek_asks_for_pgoutput_of_the_publication_and_does_not_consume() -> None:
    """peek passes proto_version 1 and publication newsroom_cdc; a second peek sees the same batch."""
    slot, fake = slot_with(BATCH)
    first = slot.peek()
    assert [m.kind for m in first] == ["B", "R", "U", "C"]
    assert slot.peek() == first
    query, params = next((q, p) for q, p in fake.sent if "peek_binary_changes" in q)
    assert "'proto_version'" in query and "'publication_names'" in query
    assert params == ("lake_cdc", None, None, "1", "newsroom_cdc")


def test_advance_past_the_batch_leaves_nothing_pending() -> None:
    """Advancing to the LSN of the last message empties the slot and returns the new position."""
    slot, _ = slot_with(BATCH)
    last = slot.peek()[-1].lsn
    assert slot.advance(last) == Lsn.parse("0/150")
    assert slot.peek() == []


def test_advance_refuses_to_move_back() -> None:
    """A position behind the slot would replay a batch already in raw: ValueError, nothing sent."""
    slot, fake = slot_with(BATCH, start="0/150")
    with pytest.raises(ValueError, match="back"):
        slot.advance(Lsn.parse("0/120"))
    assert not any("pg_replication_slot_advance" in q for q, _ in fake.sent)


def test_lag_is_wal_held_back() -> None:
    """Lag = current WAL position − confirmed position, in bytes."""
    slot, _ = slot_with(BATCH, start="0/150")
    assert slot.lag() == 0x200 - 0x150


def test_missing_slot_is_reported_not_created() -> None:
    """peek, advance and lag on a missing slot raise SlotMissingError instead of creating it."""
    slot, fake = slot_with(BATCH, start=None)
    for call in (slot.peek, slot.lag, lambda: slot.advance(Lsn.parse("0/1"))):
        with pytest.raises(SlotMissingError):
            call()
    assert fake.slot is None


def test_drop_removes_the_slot_once() -> None:
    """drop returns True when the slot existed and False afterwards."""
    slot, _ = slot_with(BATCH)
    assert slot.drop() is True
    assert slot.drop() is False and slot.state() is None


def test_cli_peek_then_advance_reports_an_empty_slot() -> None:
    """make cdc-peek lists the four messages of one transaction; cdc-advance moves past them."""
    slot, _ = slot_with(BATCH)
    out = io.StringIO()
    cli = SlotCli(slot, out=out)
    cli.peek(limit=None)
    assert "4 messages, 1 transactions: B=1, C=1, R=1, U=1" in out.getvalue()
    cli.advance(None)
    cli.peek(limit=None)
    assert out.getvalue().rstrip().endswith("0 messages, 0 transactions: nothing pending")


def test_cli_decode_prints_one_line_per_change() -> None:
    """make cdc-peek DECODE=1 prints the decoded records of the recorded article life."""
    import json
    from pathlib import Path

    fixture = json.loads((Path(__file__).parents[2] / "tests/fixtures/pgoutput/article_life.json").read_text())
    messages = [(m["lsn"], str(m["xid"]), bytes.fromhex(m["data"])) for m in fixture["messages"]]
    slot, _ = slot_with(messages)
    out = io.StringIO()
    SlotCli(slot, out=out).peek(limit=None, decode=True)
    *lines, summary = out.getvalue().splitlines()
    assert summary.startswith("13 messages, 4 transactions")
    assert [line.split()[2] for line in lines] == ["I", "U", "U", "D"]
    assert "status=published" in lines[2] and "section_id=society" in lines[2]
    assert "(from old row: body)" in lines[1]
