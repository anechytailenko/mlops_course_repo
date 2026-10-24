"""The initial snapshot of CDC: rows that existed before the slot are not in the WAL (design 5.2).

Read as lake_cdc in one REPEATABLE READ transaction, so all tables come from the same moment;
every value is cast to text, the form pgoutput sends, so raw holds one format. users is read
only through the columns the role may see, which are those of the publication.
"""

from collections.abc import Callable, Sequence

import psycopg
from psycopg import sql

from news.cdc.lsn import Lsn
from news.cdc.raw import SnapshotRows
from news.config import CDC_TABLES

Connect = Callable[[], psycopg.Connection]


class TableSnapshot:
    """Reads the current rows of the published tables, with the WAL position and time of the read."""

    def __init__(self, connect: Connect, tables: Sequence[str] = CDC_TABLES) -> None:
        """Takes a factory of lake_cdc connections to newsroom and the tables to read."""
        self._connect = connect
        self.tables = tuple(tables)

    def take(self) -> SnapshotRows:
        """Returns every row of every table as text, read in one consistent transaction."""
        with self._connect() as conn:
            conn.isolation_level = psycopg.IsolationLevel.REPEATABLE_READ
            with conn.transaction():
                lsn, taken_at = conn.execute("SELECT pg_current_wal_lsn()::text, now()").fetchone()
                tables = {table: self._rows(conn, table) for table in self.tables}
        return SnapshotRows(Lsn.parse(lsn), taken_at, tables)

    def _rows(self, conn: psycopg.Connection, table: str) -> list[dict[str, str | None]]:
        """Returns the rows of one table, every visible column cast to text, in column order."""
        columns = [name for (name,) in conn.execute(
            "SELECT column_name FROM information_schema.columns "
            "WHERE table_schema = 'public' AND table_name = %s ORDER BY ordinal_position",
            (table,),
        )]
        if not columns:
            raise LookupError(f"table {table} has no columns visible to the CDC role")
        query = sql.SQL("SELECT {} FROM {}").format(
            sql.SQL(", ").join(sql.SQL("{}::text").format(sql.Identifier(c)) for c in columns), sql.Identifier(table)
        )
        return [dict(zip(columns, row, strict=True)) for row in conn.execute(query)]

