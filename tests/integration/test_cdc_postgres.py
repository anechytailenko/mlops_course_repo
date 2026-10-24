"""The CDC role and slot on the real PostgreSQL of docker compose (lab-2 plan, step 5.2).

Needs make up (database newsroom migrated) and LAKE_CDC_PASSWORD; skips otherwise. The slot tests
never touch Newsroom data: they use their own slot, lake_cdc_test, on a probe table with its own
publication, and drop all three at the end. The role tests run ensure() for the real role lake_cdc,
which is idempotent (make cdc-setup does the same).
"""

import os
from collections.abc import Iterator

import psycopg
import pytest

from news.cdc import CdcRole, PgOutputDecoder, ReplicationSlot
from news.config import NEWSROOM_DATABASE, MissingSettingError, PostgresSettings

pytestmark = pytest.mark.integration

PROBE_TABLE = "_cdc_probe"
PROBE_PUBLICATION = "_cdc_probe_pub"
PROBE_SLOT = "lake_cdc_test"


@pytest.fixture(scope="module")
def cdc(postgres: PostgresSettings) -> PostgresSettings:
    """Ensures the role lake_cdc with LAKE_CDC_PASSWORD and returns its settings; skips without
    the password or a migrated newsroom database."""
    try:
        settings = PostgresSettings.cdc_from_env(os.environ)
    except MissingSettingError as error:
        pytest.skip(str(error))
    with psycopg.connect(postgres.conninfo(NEWSROOM_DATABASE), autocommit=True) as admin:
        if admin.execute("SELECT to_regclass('articles')").fetchone() == (None,):
            pytest.skip("database newsroom is not migrated; run make up")
    CdcRole(lambda: psycopg.connect(postgres.conninfo(NEWSROOM_DATABASE))).ensure(settings.password)
    return settings


@pytest.fixture
def as_cdc(cdc: PostgresSettings) -> Iterator[psycopg.Connection]:
    """Yields an autocommit connection to newsroom as lake_cdc."""
    with psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True) as connection:
        yield connection


@pytest.fixture
def probe(postgres: PostgresSettings, cdc: PostgresSettings) -> Iterator[tuple[ReplicationSlot, psycopg.Connection]]:
    """Creates the probe table and publication as admin, yields a slot of lake_cdc on them and an
    admin connection for writes, then drops the slot, publication and table."""
    admin = psycopg.connect(postgres.conninfo(NEWSROOM_DATABASE), autocommit=True)
    admin.execute(f"CREATE TABLE IF NOT EXISTS {PROBE_TABLE} (id int PRIMARY KEY, note text)")
    admin.execute(f"DROP PUBLICATION IF EXISTS {PROBE_PUBLICATION}")
    admin.execute(f"CREATE PUBLICATION {PROBE_PUBLICATION} FOR TABLE {PROBE_TABLE}")
    slot = ReplicationSlot(
        lambda: psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True),
        name=PROBE_SLOT,
        publication=PROBE_PUBLICATION,
    )
    slot.drop()
    try:
        yield slot, admin
    finally:
        slot.drop()
        admin.execute(f"DROP PUBLICATION IF EXISTS {PROBE_PUBLICATION}")
        admin.execute(f"DROP TABLE IF EXISTS {PROBE_TABLE}")
        admin.close()


def test_role_reads_the_published_columns(as_cdc: psycopg.Connection) -> None:
    """lake_cdc can read articles, sections and the public columns of users (initial snapshot)."""
    as_cdc.execute("SELECT count(*) FROM articles").fetchone()
    as_cdc.execute("SELECT count(*) FROM sections").fetchone()
    as_cdc.execute("SELECT id, name, role, created_at FROM users LIMIT 1").fetchall()


def test_role_cannot_read_password_hashes(as_cdc: psycopg.Connection) -> None:
    """users.password_hash is outside the grant, as it is outside the publication."""
    with pytest.raises(psycopg.errors.InsufficientPrivilege):
        as_cdc.execute("SELECT password_hash FROM users LIMIT 1")


def test_role_cannot_write(as_cdc: psycopg.Connection) -> None:
    """The pipeline only reads: an UPDATE of a product table is refused."""
    with pytest.raises(psycopg.errors.InsufficientPrivilege):
        as_cdc.execute("UPDATE sections SET name = name")


def test_publication_leaves_password_hash_out(as_cdc: psycopg.Connection) -> None:
    """newsroom_cdc streams articles, sections and users without password_hash."""
    rows = dict(as_cdc.execute("SELECT tablename, attnames FROM pg_publication_tables WHERE pubname = 'newsroom_cdc'"))
    assert set(rows) == {"articles", "users", "sections"}
    assert "password_hash" not in rows["users"] and "id" in rows["users"]


def test_slot_keeps_changes_until_advanced(probe: tuple[ReplicationSlot, psycopg.Connection]) -> None:
    """create → nothing pending; a committed INSERT and UPDATE appear as B R I U C; a second peek
    returns the same messages; advance to the last one leaves nothing and lag stays small."""
    slot, admin = probe
    assert slot.create() is True
    state = slot.state()
    assert (state.plugin, state.database) == ("pgoutput", NEWSROOM_DATABASE)
    assert slot.peek() == []
    with admin.transaction():
        admin.execute(f"INSERT INTO {PROBE_TABLE} VALUES (1, 'draft')")
        admin.execute(f"UPDATE {PROBE_TABLE} SET note = 'published' WHERE id = 1")
    messages = slot.peek()
    assert [m.kind for m in messages] == ["B", "R", "I", "U", "C"]
    assert len({m.xid for m in messages}) == 1
    assert slot.peek() == messages
    slot.advance(messages[-1].lsn)
    assert slot.peek() == []
    assert slot.state().confirmed_flush >= messages[-1].lsn
    assert slot.lag() < 1024 * 1024


def test_rolled_back_changes_never_reach_the_slot(probe: tuple[ReplicationSlot, psycopg.Connection]) -> None:
    """Logical decoding streams committed transactions only."""
    slot, admin = probe
    slot.create()
    with pytest.raises(RuntimeError), admin.transaction():
        admin.execute(f"INSERT INTO {PROBE_TABLE} VALUES (2, 'never')")
        raise RuntimeError("roll back")
    assert slot.peek() == []


def test_decoded_users_never_carry_the_password_hash(postgres: PostgresSettings, cdc: PostgresSettings) -> None:
    """Live: a probe copy of users with the column list of newsroom_cdc; the decoded insert has the
    four published columns, and the hash is in none of the message bytes."""
    table, publication = "_cdc_probe_users", "_cdc_probe_users_pub"
    secret = "$2a$10$" + "probe-hash-never-streamed".ljust(53, "x")
    admin = psycopg.connect(postgres.conninfo(NEWSROOM_DATABASE), autocommit=True)
    slot = ReplicationSlot(
        lambda: psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True), name=PROBE_SLOT, publication=publication
    )
    try:
        admin.execute(f"CREATE TABLE IF NOT EXISTS {table} (LIKE users INCLUDING DEFAULTS INCLUDING CONSTRAINTS)")
        admin.execute(f"DROP PUBLICATION IF EXISTS {publication}")
        admin.execute(f"CREATE PUBLICATION {publication} FOR TABLE {table} (id, name, role, created_at)")
        slot.drop()
        slot.create()
        admin.execute(f"INSERT INTO {table} (id, name, role, password_hash) VALUES ('profile/jane-doe', 'Jane Doe', 'writer', %s)", (secret,))
        messages = slot.peek()
        (record,) = PgOutputDecoder().decode(messages)
        assert (record.op, record.row["id"], record.row["role"]) == ("I", "profile/jane-doe", "writer")
        assert set(record.row) == {"id", "name", "role", "created_at"}
        assert not any(secret.encode() in m.data for m in messages)
    finally:
        slot.drop()
        admin.execute(f"DROP PUBLICATION IF EXISTS {publication}")
        admin.execute(f"DROP TABLE IF EXISTS {table}")
        admin.close()
