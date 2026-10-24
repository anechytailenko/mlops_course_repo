"""Decoder of the pgoutput protocol, version 1: slot messages → change records (design 5.2; plan 5.3).

Lossless on purpose, because raw is the only copy once the slot has moved: every column value is
kept as the text PostgreSQL sent, NULL stays None, and a value PostgreSQL left out as "unchanged
TOAST" is taken from the old row (REPLICA IDENTITY FULL sends it) and listed in `unchanged`.
Typing, renaming and business rules belong to transform, not here. Message formats:
https://www.postgresql.org/docs/16/protocol-logicalrep-message-formats.html
"""

import struct
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field, replace
from datetime import UTC, datetime, timedelta

from news.cdc.lsn import Lsn
from news.cdc.slot import WalMessage

POSTGRES_EPOCH = datetime(2000, 1, 1, tzinfo=UTC)
NO_LSN = Lsn(0)

Row = dict[str, str | None]


class DecodeError(ValueError):
    """The bytes do not follow pgoutput version 1: a decoder bug or a protocol the decoder does not know."""


@dataclass(frozen=True)
class Column:
    """One column of a Relation message: name, type OID, type modifier, part of the replica identity."""

    name: str
    type_oid: int
    type_modifier: int
    is_key: bool


@dataclass(frozen=True)
class Relation:
    """A table as the stream describes it; Insert, Update and Delete refer to it by OID."""

    oid: int
    schema: str
    name: str
    replica_identity: str
    columns: tuple[Column, ...]


@dataclass(frozen=True)
class ChangeRecord:
    """One committed row change, the unit of the raw layer.

    op is I, U or D (T for a TRUNCATE, one record per table). row is the row after the change, for
    a D the row before it. old is the row before an U or D (all columns with REPLICA IDENTITY FULL).
    unchanged names the columns PostgreSQL did not resend (unchanged TOAST), filled from old.
    end_lsn is the end of the transaction's commit record: the slot is advanced to it once the
    transaction is in raw (commit_lsn is the start of that record, so advancing there would
    replay the transaction)."""

    lsn: Lsn
    commit_lsn: Lsn
    commit_ts: datetime
    xid: int
    op: str
    schema: str
    table: str
    row: Row
    old: Row | None = None
    unchanged: tuple[str, ...] = ()
    end_lsn: Lsn = NO_LSN


@dataclass
class _Transaction:
    """The transaction between Begin and Commit: its ids and the records decoded so far."""

    xid: int
    commit_lsn: Lsn
    commit_ts: datetime
    records: list[ChangeRecord] = field(default_factory=list)


class _Reader:
    """Reads big-endian integers, null-terminated strings and byte runs from one message."""

    def __init__(self, data: bytes) -> None:
        """Takes the message bytes; the position starts after the type byte."""
        self.data = data
        self.pos = 1

    def int(self, size: int) -> int:
        """Reads a signed integer of 1, 2, 4 or 8 bytes."""
        fmt = {1: ">b", 2: ">h", 4: ">i", 8: ">q"}[size]
        return self._unpack(fmt, size)

    def uint(self, size: int) -> int:
        """Reads an unsigned integer of 4 or 8 bytes (OIDs, LSNs)."""
        return self._unpack({4: ">I", 8: ">Q"}[size], size)

    def byte(self) -> str:
        """Reads one byte as a character (a tuple or message marker)."""
        return chr(self._unpack(">B", 1))

    def string(self) -> str:
        """Reads a null-terminated UTF-8 string."""
        end = self.data.find(b"\x00", self.pos)
        if end < 0:
            raise DecodeError("string without its terminating zero byte")
        text = self.data[self.pos:end].decode()
        self.pos = end + 1
        return text

    def bytes(self, length: int) -> bytes:
        """Reads exactly length bytes."""
        if length < 0 or self.pos + length > len(self.data):
            raise DecodeError(f"value of {length} bytes runs past the end of the message")
        chunk = self.data[self.pos:self.pos + length]
        self.pos += length
        return chunk

    def done(self) -> None:
        """Checks that the whole message was read; trailing bytes mean the layout was misread."""
        if self.pos != len(self.data):
            raise DecodeError(f"{len(self.data) - self.pos} bytes left after {self.data[:1]!r} message")

    def _unpack(self, fmt: str, size: int) -> int:
        """Unpacks one integer at the position and moves past it."""
        if self.pos + size > len(self.data):
            raise DecodeError("message ends inside a number")
        (value,) = struct.unpack_from(fmt, self.data, self.pos)
        self.pos += size
        return value


class PgOutputDecoder:
    """Turns WalMessage batches from ReplicationSlot.peek into ChangeRecords, one transaction at a time.

    Stateful: Relation messages describe a table once per decoding session, so the decoder keeps
    them by OID and must see the batch from its first message. Records are released only at their
    Commit, so a batch cut inside a transaction yields nothing of it (see `open_transaction`)."""

    def __init__(self) -> None:
        """Starts with no known tables and no open transaction."""
        self.relations: dict[int, Relation] = {}
        self.open_transaction: _Transaction | None = None

    def decode(self, messages: Iterable[WalMessage]) -> Iterator[ChangeRecord]:
        """Yields the records of every committed transaction in messages, in WAL order."""
        for message in messages:
            yield from self._message(message)

    def _message(self, message: WalMessage) -> list[ChangeRecord]:
        """Decodes one message; returns the records of a transaction at its Commit, else nothing."""
        reader = _Reader(message.data)
        kind = message.kind
        if kind == "B":
            self._begin(reader)
        elif kind == "C":
            return self._commit(reader)
        elif kind == "R":
            self._relation(reader)
        elif kind in "IUD":
            self._current("change").records.append(self._change(kind, reader, message.lsn))
        elif kind == "T":
            self._current("Truncate").records.extend(self._truncate(reader, message.lsn))
        elif kind in "YO":
            reader.pos = len(reader.data)
        else:
            raise DecodeError(f"unknown pgoutput message {kind!r} at {message.lsn}")
        reader.done()
        return []

    def _begin(self, reader: _Reader) -> None:
        """Begin: final LSN of the transaction, commit time, xid."""
        if self.open_transaction is not None:
            raise DecodeError(f"Begin inside transaction {self.open_transaction.xid}")
        commit_lsn = Lsn(reader.uint(8))
        commit_ts = _timestamp(reader.int(8))
        self.open_transaction = _Transaction(reader.uint(4), commit_lsn, commit_ts)

    def _commit(self, reader: _Reader) -> list[ChangeRecord]:
        """Commit: flags, commit LSN, end LSN, commit time; releases the transaction's records."""
        transaction = self._current("Commit")
        reader.int(1)
        commit_lsn = Lsn(reader.uint(8))
        end_lsn = Lsn(reader.uint(8))
        reader.int(8)
        reader.done()
        if commit_lsn != transaction.commit_lsn:
            raise DecodeError(f"Commit {commit_lsn} does not match Begin {transaction.commit_lsn}")
        self.open_transaction = None
        return [replace(record, end_lsn=end_lsn) for record in transaction.records]

    def _relation(self, reader: _Reader) -> None:
        """Relation: OID, schema, name, replica identity, then each column's flags, name, type and modifier."""
        oid = reader.uint(4)
        schema, name = reader.string(), reader.string()
        identity = reader.byte()
        columns = tuple(
            Column(is_key=bool(reader.int(1) & 1), name=reader.string(), type_oid=reader.uint(4), type_modifier=reader.int(4))
            for _ in range(reader.int(2))
        )
        self.relations[oid] = Relation(oid, schema, name, identity, columns)

    def _change(self, kind: str, reader: _Reader, lsn: Lsn) -> ChangeRecord:
        """Insert (N tuple), Update (optional K or O tuple, then N) or Delete (K or O tuple)."""
        relation = self._table(reader.uint(4))
        marker = reader.byte()
        old = None
        if marker in "KO":
            old = self._tuple(reader, relation)
            if kind == "D":
                return self._record(lsn, "D", relation, old, old, ())
            marker = reader.byte()
        if marker != "N":
            raise DecodeError(f"{kind} message without the new row at {lsn}")
        new, unchanged = self._tuple_with_markers(reader, relation)
        if unchanged:
            if old is None:
                raise DecodeError(f"unchanged TOAST columns {unchanged} without an old row: set REPLICA IDENTITY FULL")
            new = {name: old[name] if name in unchanged else value for name, value in new.items()}
        return self._record(lsn, kind, relation, new, old, unchanged)

    def _truncate(self, reader: _Reader, lsn: Lsn) -> list[ChangeRecord]:
        """Truncate: number of tables, options, their OIDs; one T record per table."""
        count = reader.int(4)
        reader.int(1)
        return [self._record(lsn, "T", self._table(reader.uint(4)), {}, None, ()) for _ in range(count)]

    def _tuple(self, reader: _Reader, relation: Relation) -> Row:
        """Reads a tuple that may not leave values out (old rows)."""
        row, unchanged = self._tuple_with_markers(reader, relation)
        if unchanged:
            raise DecodeError(f"old row of {relation.name} leaves out {unchanged}")
        return row

    def _tuple_with_markers(self, reader: _Reader, relation: Relation) -> tuple[Row, tuple[str, ...]]:
        """TupleData: column count, then per column n (NULL), u (unchanged TOAST) or t (text with length)."""
        count = reader.int(2)
        if count != len(relation.columns):
            raise DecodeError(f"{count} values for the {len(relation.columns)} columns of {relation.name}")
        row: Row = {}
        unchanged: list[str] = []
        for column in relation.columns:
            marker = reader.byte()
            if marker == "n":
                row[column.name] = None
            elif marker == "u":
                row[column.name] = None
                unchanged.append(column.name)
            elif marker == "t":
                row[column.name] = reader.bytes(reader.int(4)).decode()
            else:
                raise DecodeError(f"value marker {marker!r} in {relation.name}.{column.name} (binary mode is off)")
        return row, tuple(unchanged)

    def _record(self, lsn: Lsn, op: str, relation: Relation, row: Row, old: Row | None, unchanged: tuple[str, ...]) -> ChangeRecord:
        """Builds a record of the open transaction."""
        transaction = self._current(op)
        return ChangeRecord(lsn, transaction.commit_lsn, transaction.commit_ts, transaction.xid, op,
                            relation.schema, relation.name, row, old, unchanged)

    def _table(self, oid: int) -> Relation:
        """Returns the Relation of oid; DecodeError if the batch did not start with its description."""
        try:
            return self.relations[oid]
        except KeyError:
            raise DecodeError(f"change of table OID {oid} before its Relation message") from None

    def _current(self, what: str) -> _Transaction:
        """Returns the open transaction; DecodeError for a message outside Begin…Commit."""
        if self.open_transaction is None:
            raise DecodeError(f"{what} outside a transaction")
        return self.open_transaction


def _timestamp(microseconds: int) -> datetime:
    """Converts PostgreSQL time (microseconds since 2000-01-01 UTC) to an aware datetime."""
    return POSTGRES_EPOCH + timedelta(microseconds=microseconds)
