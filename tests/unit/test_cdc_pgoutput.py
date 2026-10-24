"""Unit tests of news.cdc.pgoutput on real pgoutput bytes recorded from PostgreSQL 16.

tests/fixtures/pgoutput/article_life.json holds one synthetic article's life on a probe copy of
articles (REPLICA IDENTITY FULL): insert as draft, suggestion, publication, deletion; four
transactions, 13 messages. Re-record with tests/fixtures/pgoutput/record.py after a schema change.
"""

import json
import re
import struct
from pathlib import Path

import pytest

from news.cdc.lsn import Lsn
from news.cdc.pgoutput import ChangeRecord, DecodeError, PgOutputDecoder
from news.cdc.slot import WalMessage

ROOT = Path(__file__).parents[2]
FIXTURE = json.loads((ROOT / "tests/fixtures/pgoutput/article_life.json").read_text())
MIGRATION = ROOT / "services/article-service/migrations/00001_newsroom_schema.sql"
MESSAGES = [WalMessage(Lsn.parse(m["lsn"]), m["xid"], bytes.fromhex(m["data"])) for m in FIXTURE["messages"]]
TOAST_THRESHOLD = 2000


def decode(messages: list[WalMessage] = MESSAGES) -> list[ChangeRecord]:
    """Decodes messages with a fresh decoder."""
    return list(PgOutputDecoder().decode(messages))


def test_fixture_is_one_article_life() -> None:
    """13 messages, four transactions: B R I C, B U C, B U C, B D C."""
    assert "".join(m.kind for m in MESSAGES) == "BRICBUCBUCBDC"


def test_one_record_per_change_in_commit_order() -> None:
    """I, U, U, D on the probe table, each in its own transaction, with increasing LSN and commit time."""
    records = decode()
    assert [r.op for r in records] == ["I", "U", "U", "D"]
    assert {(r.schema, r.table) for r in records} == {("public", FIXTURE["table"])}
    assert len({r.xid for r in records}) == 4
    assert [r.lsn for r in records] == sorted(r.lsn for r in records)
    assert [r.commit_ts for r in records] == sorted(r.commit_ts for r in records)
    assert all(r.commit_ts.tzinfo is not None for r in records)


def test_the_life_reads_like_design_section_2() -> None:
    """draft without a suggestion → suggestion environment → published as society → deleted."""
    insert, suggest, publish, delete = decode()
    assert (insert.row["status"], insert.row["suggested_section"], insert.row["section_id"]) == ("draft", None, None)
    assert (suggest.row["suggested_section"], suggest.row["suggestion_shown"], suggest.row["lock_version"]) == ("environment", "t", "2")
    assert (publish.row["status"], publish.row["section_id"], publish.row["published_by"]) == ("published", "society", "admin")
    assert delete.row == publish.row and delete.old == publish.row


def test_body_is_in_every_record_even_when_postgres_left_it_out() -> None:
    """The ~13 KB body is TOASTed: updates resend it as "unchanged"; the decoder takes it from the
    old row (REPLICA IDENTITY FULL) and says so in unchanged."""
    insert, suggest, publish, delete = decode()
    assert len(insert.row["body"]) > TOAST_THRESHOLD
    assert suggest.unchanged == publish.unchanged == ("body",)
    assert insert.unchanged == delete.unchanged == ()
    assert {r.row["body"] for r in (insert, suggest, publish, delete)} == {insert.row["body"]}


def test_values_stay_text_and_null_stays_none() -> None:
    """Lossless: numbers, booleans and timestamps keep PostgreSQL's text form; typing is transform's job."""
    insert, _, publish, _ = decode()
    assert insert.row["lock_version"] == "1" and insert.row["published_at"] is None
    assert publish.row["published_at"] == "2026-10-02 11:47:00+00"
    assert all(value is None or isinstance(value, str) for value in publish.row.values())


def test_relation_has_the_columns_of_articles() -> None:
    """The probe copies articles, so its Relation lists the columns of the migration in order; a
    schema change makes this fail until the fixture is re-recorded."""
    decoder = PgOutputDecoder()
    list(decoder.decode(MESSAGES))
    (relation,) = decoder.relations.values()
    block = re.search(r"CREATE TABLE articles \((.*?)\n    CONSTRAINT", MIGRATION.read_text(), re.DOTALL).group(1)
    columns = [line.split()[0] for line in block.strip().splitlines()]
    assert [c.name for c in relation.columns] == columns
    assert relation.replica_identity == "f"


def test_a_cut_batch_releases_nothing_of_the_open_transaction() -> None:
    """Records leave the decoder only at Commit: B R I without C gives nothing and stays open."""
    decoder = PgOutputDecoder()
    assert list(decoder.decode(MESSAGES[:3])) == []
    assert decoder.open_transaction is not None and len(decoder.open_transaction.records) == 1


def test_a_batch_must_start_with_the_table_description() -> None:
    """A change whose Relation message was not seen is a DecodeError, not a guess."""
    with pytest.raises(DecodeError, match="before its Relation"):
        decode(MESSAGES[4:])


def corrupt(index: int, data: bytes) -> list[WalMessage]:
    """Returns the fixture with message index replaced by data."""
    messages = list(MESSAGES)
    messages[index] = WalMessage(MESSAGES[index].lsn, MESSAGES[index].xid, data)
    return messages


@pytest.mark.parametrize(
    ("index", "data", "error"),
    [
        (2, MESSAGES[2].data + b"\x00", "bytes left"),
        (2, MESSAGES[2].data[:-5], "past the end|inside a number"),
        (0, b"Z" + MESSAGES[0].data[1:], "unknown pgoutput message"),
        (3, MESSAGES[3].data[:2] + b"\x00" * 8 + MESSAGES[3].data[10:], "does not match Begin"),
    ],
)
def test_misread_bytes_fail_loudly(index: int, data: bytes, error: str) -> None:
    """Trailing bytes, a cut value, an unknown type or a Commit of another transaction raise
    DecodeError: a structural bug must stop extract before anything reaches raw."""
    with pytest.raises(DecodeError, match=error):
        decode(corrupt(index, data))


def test_truncate_gives_one_record_per_table() -> None:
    """A TRUNCATE inside a transaction is a T record with an empty row."""
    decoder = PgOutputDecoder()
    list(decoder.decode(MESSAGES[:2]))
    (oid,) = decoder.relations
    truncate = WalMessage(MESSAGES[2].lsn, MESSAGES[2].xid, b"T" + struct.pack(">ibI", 1, 0, oid))
    records = list(decoder.decode([truncate, MESSAGES[3]]))
    assert [(r.op, r.table, r.row) for r in records] == [("T", FIXTURE["table"], {})]


def test_end_lsn_is_where_the_slot_moves_after_the_transaction() -> None:
    """end_lsn comes from Commit and equals the LSN peek reports for the Commit message, past commit_lsn."""
    records = decode()
    commits = [m.lsn for m in MESSAGES if m.kind == "C"]
    assert [r.end_lsn for r in records] == commits
    assert all(r.commit_lsn < r.end_lsn for r in records)
