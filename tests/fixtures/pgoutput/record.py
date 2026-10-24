"""Records the pgoutput fixture of the decoder tests from the real PostgreSQL of make up (plan 5.3).

    uv run --env-file .env python tests/fixtures/pgoutput/record.py

It never touches Newsroom data: a probe copy of articles (same columns, defaults and checks, no
foreign keys, REPLICA IDENTITY FULL) gets its own publication and its own slot of lake_cdc; one
synthetic article goes through the life of design 2 (draft, suggestion, publication, deletion),
the slot is peeked, and everything is dropped. The messages are saved as hex in article_life.json.
"""

import json
import os
import random
import sys
from datetime import UTC, datetime
from pathlib import Path

import psycopg

from news.cdc import ReplicationSlot
from news.config import NEWSROOM_DATABASE, PostgresSettings

TABLE = "_cdc_probe_articles"
PUBLICATION = "_cdc_probe_articles_pub"
SLOT = "lake_cdc_fixture"
OUT = Path(__file__).with_name("article_life.json")
ARTICLE = "environment/2026/oct/02/heatwave-closes-schools"


def body() -> str:
    """Returns ~12 KB of seeded pseudo-random words: large and incompressible enough to be TOASTed."""
    rng = random.Random(7)
    words = ("".join(rng.choice("abcdefghijklmnopqrstuvwxyz") for _ in range(rng.randint(2, 11))) for _ in range(1800))
    return "Heatwave closes hundreds of schools. " + " ".join(words)


def life(admin: psycopg.Connection) -> None:
    """Commits the four transactions of the fixture, one per step of the article's life."""
    with admin.transaction():
        admin.execute(
            f"INSERT INTO {TABLE} (id, author_id, headline, standfirst, body, created_at, updated_at) "
            "VALUES (%s, 'profile/jane-doe', 'Heatwave closes hundreds of schools', "
            "'<p>Temperatures above 40C</p>', %s, %s, %s)",
            (ARTICLE, body(), datetime(2026, 10, 2, 10, 2, tzinfo=UTC), datetime(2026, 10, 2, 10, 2, tzinfo=UTC)),
        )
    with admin.transaction():
        admin.execute(
            f"UPDATE {TABLE} SET suggested_section = 'environment', suggestion_model_version = '7', "
            "suggestion_shown = true, suggested_at = %s, lock_version = lock_version + 1, updated_at = %s WHERE id = %s",
            (datetime(2026, 10, 2, 10, 2, 4, tzinfo=UTC), datetime(2026, 10, 2, 10, 2, 4, tzinfo=UTC), ARTICLE),
        )
    with admin.transaction():
        admin.execute(
            f"UPDATE {TABLE} SET status = 'published', section_id = 'society', published_by = 'admin', "
            "published_at = %s, lock_version = lock_version + 1, updated_at = %s WHERE id = %s",
            (datetime(2026, 10, 2, 11, 47, tzinfo=UTC), datetime(2026, 10, 2, 11, 47, tzinfo=UTC), ARTICLE),
        )
    with admin.transaction():
        admin.execute(f"DELETE FROM {TABLE} WHERE id = %s", (ARTICLE,))


def main() -> int:
    """Creates the probe, records its messages to article_life.json and drops the probe."""
    admin_settings = PostgresSettings.from_env(os.environ)
    cdc = PostgresSettings.cdc_from_env(os.environ)
    admin = psycopg.connect(admin_settings.conninfo(NEWSROOM_DATABASE), autocommit=True)
    slot = ReplicationSlot(
        lambda: psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True), name=SLOT, publication=PUBLICATION
    )
    try:
        admin.execute(f"DROP TABLE IF EXISTS {TABLE}")
        admin.execute(f"CREATE TABLE {TABLE} (LIKE articles INCLUDING DEFAULTS INCLUDING CONSTRAINTS)")
        admin.execute(f"ALTER TABLE {TABLE} ADD PRIMARY KEY (id), REPLICA IDENTITY FULL")
        admin.execute(f"DROP PUBLICATION IF EXISTS {PUBLICATION}")
        admin.execute(f"CREATE PUBLICATION {PUBLICATION} FOR TABLE {TABLE}")
        slot.drop()
        slot.create()
        life(admin)
        messages = slot.peek()
        (version,) = admin.execute("SHOW server_version").fetchone()
        OUT.write_text(json.dumps({
            "recorded_with": f"PostgreSQL {version}",
            "proto_version": 1,
            "publication": PUBLICATION,
            "table": TABLE,
            "messages": [{"lsn": str(m.lsn), "xid": m.xid, "data": m.data.hex()} for m in messages],
        }, indent=1) + "\n")
        print(f"{len(messages)} messages: {''.join(m.kind for m in messages)} → {OUT.name}")
    finally:
        slot.drop()
        admin.execute(f"DROP PUBLICATION IF EXISTS {PUBLICATION}")
        admin.execute(f"DROP TABLE IF EXISTS {TABLE}")
        admin.close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
