"""The logical replication slot lake_cdc on database newsroom (design 5.2, CDC; lab-2 plan, step 5.2).

The pipeline reads the slot through SQL functions over an ordinary connection of the role lake_cdc,
so no replication-protocol connection is needed. peek returns the pgoutput messages without
consuming them; the slot moves only when advance is called, after the whole batch is in raw.
"""

from collections.abc import Callable
from dataclasses import dataclass

import psycopg

from news.cdc.lsn import Lsn
from news.config import CDC_PUBLICATION, CDC_SLOT

Connect = Callable[[], psycopg.Connection]

PGOUTPUT_PROTO_VERSION = "1"


class SlotMissingError(RuntimeError):
    """The slot does not exist: run make cdc-setup (or the reset of Init) first."""


@dataclass(frozen=True)
class WalMessage:
    """One pgoutput message from the slot: its WAL position, transaction id and undecoded bytes."""

    lsn: Lsn
    xid: int
    data: bytes

    @property
    def kind(self) -> str:
        """Returns the message type, the first byte: B(egin), R(elation), I, U, D, C(ommit), T(runcate)…"""
        return chr(self.data[0]) if self.data else ""


@dataclass(frozen=True)
class SlotState:
    """The row of pg_replication_slots for one slot, plus how much WAL it holds back."""

    name: str
    plugin: str
    database: str
    active: bool
    confirmed_flush: Lsn
    wal_status: str
    lag_bytes: int


class ReplicationSlot:
    """Adapter over the slot functions of PostgreSQL: create, state, peek, advance, lag, drop.

    The connection factory is injected (role lake_cdc on database newsroom), so unit tests pass a
    fake. Every call opens its own short autocommit connection: slot functions must not run inside
    a transaction that has written, and the DAG tasks of one run are separate processes anyway.
    """

    def __init__(self, connect: Connect, name: str = CDC_SLOT, publication: str = CDC_PUBLICATION) -> None:
        """Takes the connection factory, the slot name and the publication whose tables it streams."""
        self._connect = connect
        self.name = name
        self.publication = publication

    def create(self) -> bool:
        """Creates the slot with the pgoutput plugin unless it exists; returns True if it was created.
        Changes committed before this moment are not in the slot (initial snapshot, design 5.2)."""
        with self._connect() as conn:
            if self._state(conn) is not None:
                return False
            conn.execute("SELECT pg_create_logical_replication_slot(%s, 'pgoutput')", (self.name,))
            return True

    def state(self) -> SlotState | None:
        """Returns the slot's position, activity and lag, or None if the slot does not exist."""
        with self._connect() as conn:
            return self._state(conn)

    def peek(self, upto: Lsn | None = None, limit: int | None = None) -> list[WalMessage]:
        """Returns the messages after the slot's position without consuming them, in WAL order.
        upto stops at an LSN and limit after that many changes; PostgreSQL never splits a
        transaction, so a batch always ends with a Commit. SlotMissingError without the slot."""
        with self._connect() as conn:
            self._require(conn)
            rows = conn.execute(
                "SELECT lsn::text, xid::text, data FROM pg_logical_slot_peek_binary_changes("
                "%s, %s::pg_lsn, %s, 'proto_version', %s, 'publication_names', %s)",
                (self.name, str(upto) if upto else None, limit, PGOUTPUT_PROTO_VERSION, self.publication),
            ).fetchall()
        return [WalMessage(Lsn.parse(lsn), int(xid), bytes(data)) for lsn, xid, data in rows]

    def current_lsn(self) -> Lsn:
        """Returns the server's current WAL write position (pg_current_wal_lsn)."""
        with self._connect() as conn:
            (lsn,) = conn.execute("SELECT pg_current_wal_lsn()::text").fetchone()
        return Lsn.parse(lsn)

    def advance(self, lsn: Lsn) -> Lsn:
        """Moves the slot to lsn, the last message of a batch already written to raw, and returns
        the new position. PostgreSQL may then recycle the WAL before it. ValueError for a position
        behind the slot (that would replay a batch twice), SlotMissingError without the slot."""
        with self._connect() as conn:
            state = self._require(conn)
            if lsn < state.confirmed_flush:
                raise ValueError(f"cannot move {self.name} back from {state.confirmed_flush} to {lsn}")
            (end,) = conn.execute(
                "SELECT end_lsn::text FROM pg_replication_slot_advance(%s, %s::pg_lsn)", (self.name, str(lsn))
            ).fetchone()
        return Lsn.parse(end)

    def lag(self) -> int:
        """Returns the bytes of WAL the slot holds back (current WAL position − confirmed position)."""
        state = self.state()
        if state is None:
            raise SlotMissingError(f"slot {self.name} does not exist")
        return state.lag_bytes

    def drop(self) -> bool:
        """Drops the slot if it exists (the reset of Init, test cleanup); returns True if it existed."""
        with self._connect() as conn:
            if self._state(conn) is None:
                return False
            conn.execute("SELECT pg_drop_replication_slot(%s)", (self.name,))
            return True

    def _require(self, conn: psycopg.Connection) -> SlotState:
        """Returns the slot's state on conn or raises SlotMissingError."""
        state = self._state(conn)
        if state is None:
            raise SlotMissingError(f"slot {self.name} does not exist: run make cdc-setup")
        return state

    def _state(self, conn: psycopg.Connection) -> SlotState | None:
        """Reads the slot's row of pg_replication_slots on conn."""
        row = conn.execute(
            "SELECT slot_name, plugin, database, active, confirmed_flush_lsn::text, wal_status, "
            "pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn)::bigint "
            "FROM pg_replication_slots WHERE slot_name = %s",
            (self.name,),
        ).fetchone()
        if row is None:
            return None
        name, plugin, database, active, confirmed, wal_status, lag = row
        return SlotState(name, plugin, database, bool(active), Lsn.parse(confirmed), wal_status or "", int(lag or 0))
