"""Fakes shared by the CDC unit tests: an in-memory object store, a slot over recorded messages,
and the recorded article life with commit times of our choosing."""

import json
import struct
from datetime import UTC, datetime
from pathlib import Path

from news.cdc.lsn import Lsn
from news.cdc.pgoutput import POSTGRES_EPOCH
from news.cdc.raw import SnapshotRows
from news.cdc.slot import WalMessage

FIXTURE = json.loads((Path(__file__).parents[2] / "tests/fixtures/pgoutput/article_life.json").read_text())


def article_life(*commit_times: datetime) -> list[WalMessage]:
    """Returns the 13 recorded messages, the four transactions' Begin messages rewritten to commit at
    the given times (the commit time is bytes 9–16 of Begin, microseconds since 2000-01-01)."""
    messages = [WalMessage(Lsn.parse(m["lsn"]), m["xid"], bytes.fromhex(m["data"])) for m in FIXTURE["messages"]]
    begins = [i for i, m in enumerate(messages) if m.kind == "B"]
    for index, moment in zip(begins, commit_times, strict=True):
        data = bytearray(messages[index].data)
        struct.pack_into(">q", data, 9, (moment - POSTGRES_EPOCH) // _MICROSECOND)
        messages[index] = WalMessage(messages[index].lsn, messages[index].xid, bytes(data))
    return messages


_MICROSECOND = datetime(2000, 1, 1, 0, 0, 0, 1, tzinfo=UTC) - POSTGRES_EPOCH


class MemoryStore:
    """ObjectStore in a dict, with the same write-once rule as S3Store.put_once."""

    def __init__(self) -> None:
        """Starts empty."""
        self.objects: dict[str, bytes] = {}

    def exists(self, key: str) -> bool:
        """Returns whether key was written."""
        return key in self.objects

    def put_once(self, key: str, data: bytes, content_type: str) -> bool:
        """Stores data unless key exists."""
        if key in self.objects:
            return False
        self.objects[key] = data
        return True

    def put(self, key: str, data: bytes, content_type: str) -> None:
        """Stores data, replacing what was there."""
        self.objects[key] = data

    def get(self, key: str) -> bytes | None:
        """Returns the stored bytes or None."""
        return self.objects.get(key)

    def keys(self, prefix: str) -> list[str]:
        """Returns the stored keys under prefix."""
        return sorted(k for k in self.objects if k.startswith(prefix))

    def delete(self, keys: list[str]) -> int:
        """Removes the keys and returns how many there were."""
        for key in keys:
            self.objects.pop(key, None)
        return len(keys)


class FakeSlot:
    """ReplicationSlot over a list of messages: peek returns the whole transactions whose Commit is
    past the confirmed position, as PostgreSQL does; advance moves that position."""

    name = "lake_cdc"

    def __init__(self, messages: list[WalMessage], exists: bool = True) -> None:
        """Takes the WAL messages and whether the slot exists already."""
        self.messages = messages
        self.exists = exists
        self.confirmed = Lsn(0)
        self.current: Lsn | None = None
        self.advances: list[Lsn] = []

    def create(self) -> bool:
        """Creates the slot unless it exists; returns True if it was created."""
        created, self.exists = not self.exists, True
        return created

    def current_lsn(self) -> Lsn:
        """Returns the WAL position set by the test, else the last message's (nothing written since)."""
        return self.current or (self.messages[-1].lsn if self.messages else Lsn(0))

    def peek(self, upto: Lsn | None = None) -> list[WalMessage]:
        """Returns the messages of the transactions not yet confirmed. Like PostgreSQL, every peek
        is a new decoding session, so the table's Relation message comes again before its first change."""
        pending, transaction = [], []
        relation = next(m for m in self.messages if m.kind == "R") if self.messages else None
        for message in self.messages:
            if message.kind != "R":
                transaction.append(message)
            if message.kind == "C":
                if self.confirmed < message.lsn and (upto is None or message.lsn <= upto):
                    pending.extend(transaction)
                transaction = []
        if pending:
            pending.insert(1, relation)
        return pending

    def advance(self, lsn: Lsn) -> Lsn:
        """Moves the confirmed position."""
        self.advances.append(lsn)
        self.confirmed = lsn
        return lsn


class FakeSnapshot:
    """TableSnapshot returning fixed rows and counting how often it was taken."""

    def __init__(self) -> None:
        """Starts with one section and no articles."""
        self.taken = 0

    def take(self) -> SnapshotRows:
        """Returns the fixed rows."""
        self.taken += 1
        return SnapshotRows(Lsn.parse("0/AF000000"), datetime(2026, 11, 29, 9, 30, tzinfo=UTC),
                            {"sections": [{"id": "society", "name": "Society", "active": "true"}], "articles": []})
