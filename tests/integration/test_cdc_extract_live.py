"""extract end to end on the real PostgreSQL and MinIO of docker compose (plan 5.4).

Touches nothing of Newsroom or of the real raw layer: a probe table with its own publication and
slot, and its own prefix in the bucket lake, all removed at the end. Needs make up and
LAKE_CDC_PASSWORD; skips otherwise.
"""

import io
import os
import uuid
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta

import psycopg
import pyarrow.parquet as pq
import pytest

from news.cdc import CdcRole, ReplicationSlot
from news.cdc.extract import CdcExtractor
from news.cdc.raw import RawChangeWriter, hour_of
from news.cdc.snapshot import TableSnapshot
from news.config import NEWSROOM_DATABASE, MissingSettingError, PostgresSettings
from news.lake import S3Store

pytestmark = pytest.mark.integration

TABLE = "_cdc_probe_extract"
PUBLICATION = "_cdc_probe_extract_pub"
SLOT = "lake_cdc_test_extract"


@pytest.fixture
def pipeline(postgres: PostgresSettings, s3: object) -> Iterator[tuple[CdcExtractor, RawChangeWriter, psycopg.Connection, ReplicationSlot]]:
    """Builds an extractor over the probe table, a test slot and a test prefix; cleans up after."""
    try:
        cdc = PostgresSettings.cdc_from_env(os.environ)
    except MissingSettingError as error:
        pytest.skip(str(error))
    CdcRole(lambda: psycopg.connect(postgres.conninfo(NEWSROOM_DATABASE))).ensure(cdc.password)
    admin = psycopg.connect(postgres.conninfo(NEWSROOM_DATABASE), autocommit=True)
    admin.execute(f"CREATE TABLE IF NOT EXISTS {TABLE} (id int PRIMARY KEY, note text, body text)")
    admin.execute(f"ALTER TABLE {TABLE} REPLICA IDENTITY FULL")
    admin.execute(f"GRANT SELECT ON {TABLE} TO lake_cdc")
    admin.execute(f"INSERT INTO {TABLE} VALUES (0, 'before the slot', '') ON CONFLICT DO NOTHING")
    admin.execute(f"DROP PUBLICATION IF EXISTS {PUBLICATION}")
    admin.execute(f"CREATE PUBLICATION {PUBLICATION} FOR TABLE {TABLE}")

    def connect() -> psycopg.Connection:
        """Opens an autocommit connection of lake_cdc."""
        return psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True)

    slot = ReplicationSlot(connect, name=SLOT, publication=PUBLICATION)
    slot.drop()
    store = S3Store(s3)
    raw = RawChangeWriter(store, prefix=f"raw/_itest_{uuid.uuid4().hex[:8]}")
    try:
        yield CdcExtractor(slot, raw, TableSnapshot(connect, tables=[TABLE])), raw, admin, slot
    finally:
        slot.drop()
        for key in store.keys(raw.prefix + "/"):
            s3.delete_object(Bucket=store.bucket, Key=key)
        admin.execute(f"DROP PUBLICATION IF EXISTS {PUBLICATION}")
        admin.execute(f"DROP TABLE IF EXISTS {TABLE}")
        admin.close()


def test_extract_writes_the_hour_once_and_empties_the_slot(pipeline: tuple) -> None:
    """Snapshot of the row from before the slot; three committed changes land in one Parquet file of
    the current hour; the slot is empty; a rerun of the hour reads and writes nothing."""
    extract, raw, admin, slot = pipeline
    slot.create()
    admin.execute(f"INSERT INTO {TABLE} VALUES (1, 'draft', repeat('x', 9000))")
    admin.execute(f"UPDATE {TABLE} SET note = 'published' WHERE id = 1")
    admin.execute(f"DELETE FROM {TABLE} WHERE id = 1")
    start = hour_of(datetime.now(UTC))
    if datetime.now(UTC) - start > timedelta(minutes=59, seconds=50):
        pytest.skip("too close to the end of the hour")
    report = extract.run(start, start + timedelta(hours=1))
    assert report.snapshot_rows == 1 and report.pending_after == 0 and report.advanced_to is not None
    rows = pq.read_table(io.BytesIO(raw.store.get(raw.changes_key(TABLE, start)))).to_pylist()
    assert [(r["_op"], r["id"], r["note"]) for r in rows] == [("I", "1", "draft"), ("U", "1", "published"), ("D", "1", "published")]
    assert len(rows[1]["body"]) == 9000
    (snapshot_row,) = pq.read_table(io.BytesIO(raw.store.get(raw.snapshot_key(TABLE)))).to_pylist()
    assert (snapshot_row["_op"], snapshot_row["note"]) == ("S", "before the slot")
    assert slot.peek() == []
    assert extract.run(start, start + timedelta(hours=1)).skipped
