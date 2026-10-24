"""The database role lake_cdc that the CDC pipeline logs in as (design 5.2 and 6.4; lab-2 plan, step 5.2).

Least privilege: REPLICATION to read the slot, SELECT on the three published tables for the
initial snapshot, and on users only the columns of the publication, never password_hash. The role
cannot write anything. It is created by the server admin; the slot is then created by the role.
"""

from collections.abc import Callable

import psycopg
from psycopg import sql

from news.config import CDC_ROLE, CDC_TABLES, CDC_USERS_COLUMNS, NEWSROOM_DATABASE

Connect = Callable[[], psycopg.Connection]


class CdcRole:
    """Creates or updates the role and its grants as the server admin; idempotent like make seed:
    a changed LAKE_CDC_PASSWORD updates the role on the next run. The password goes to PostgreSQL
    as a quoted literal inside the statement (utility statements take no parameters) and is never
    logged by this class."""

    def __init__(self, connect_admin: Connect, name: str = CDC_ROLE, database: str = NEWSROOM_DATABASE) -> None:
        """Takes a factory of admin connections to database newsroom, the role name and the database."""
        self._connect = connect_admin
        self.name = name
        self.database = database

    def ensure(self, password: str) -> bool:
        """Creates the role or resets its password and attributes, then grants exactly the read
        access the pipeline needs, in one transaction. Returns True if the role was created."""
        if not password:
            raise ValueError("set LAKE_CDC_PASSWORD in .env")
        with self._connect() as conn:
            exists = conn.execute("SELECT 1 FROM pg_roles WHERE rolname = %s", (self.name,)).fetchone() is not None
            for statement in self.statements(password, exists):
                conn.execute(statement)
        return not exists

    def statements(self, password: str, exists: bool) -> list[sql.Composed]:
        """Returns the statements of ensure: the role, then revoke-and-grant so earlier grants
        cannot linger (a table-wide SELECT on users would expose password_hash)."""
        role = sql.Identifier(self.name)
        verb = sql.SQL("ALTER") if exists else sql.SQL("CREATE")
        published = [table for table in CDC_TABLES if table != "users"]
        return [
            sql.SQL("{} ROLE {} WITH LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD {}").format(
                verb, role, sql.Literal(password)
            ),
            sql.SQL("GRANT CONNECT ON DATABASE {} TO {}").format(sql.Identifier(self.database), role),
            sql.SQL("GRANT USAGE ON SCHEMA public TO {}").format(role),
            sql.SQL("REVOKE ALL ON ALL TABLES IN SCHEMA public FROM {}").format(role),
            sql.SQL("GRANT SELECT ON {} TO {}").format(sql.SQL(", ").join(map(sql.Identifier, published)), role),
            sql.SQL("GRANT SELECT ({}) ON users TO {}").format(
                sql.SQL(", ").join(map(sql.Identifier, CDC_USERS_COLUMNS)), role
            ),
        ]
