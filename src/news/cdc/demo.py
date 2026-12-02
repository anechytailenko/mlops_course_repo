"""A deliberately broken raw batch that makes the quality gate fail on purpose (plan 5.5, README evidence).

It goes to its own prefix raw/_demo_bad and a fixed hour, never to raw/newsroom, and the slot is
not touched. The DAG run is triggered with conf {"demo_prefix", "demo_hour"}: extract is skipped
and validate reads the demo batch. Two breaks, one per check:

* schema: the users file has the column role renamed to user_role (a migration renamed it);
* continuity: two articles jump from lock_version 1 to 3 (one change lost between OLTP and raw).
"""

from datetime import UTC, datetime, timedelta

from news.cdc.lsn import Lsn
from news.cdc.pgoutput import ChangeRecord
from news.cdc.raw import RawChangeWriter, hour_label
from news.lake import ObjectStore

DEMO_PREFIX = "raw/_demo_bad"
DEMO_HOUR = datetime(2026, 11, 28, 12, tzinfo=UTC)
ARTICLES = 10
LOST = 2


class BadBatch:
    """Builds and writes the broken batch: ARTICLES articles created and published in one hour,
    LOST of them with a lost edit, and two users with a renamed column."""

    def __init__(self, store: ObjectStore, prefix: str = DEMO_PREFIX, hour: datetime = DEMO_HOUR) -> None:
        """Takes the object store, the demo prefix and the hour to write."""
        self.raw = RawChangeWriter(store, prefix)
        self.hour = hour

    def records(self) -> list[ChangeRecord]:
        """Returns the batch's changes in WAL order."""
        changes = []
        for n in range(ARTICLES):
            created = self.hour + timedelta(minutes=2 * n)
            article = {"id": f"demo/2026/nov/28/article-{n}", "author_id": "profile/demo", "status": "draft",
                       "headline": f"Demo {n}", "standfirst": "", "body": "text", "suggested_section": None,
                       "suggestion_model_version": None, "suggestion_shown": None, "suggested_at": None,
                       "section_id": None, "published_by": None, "published_at": None, "lock_version": "1",
                       "created_at": _text(created), "updated_at": _text(created), "replayed": "f"}
            published = {**article, "status": "published", "section_id": "society", "published_by": "admin",
                         "published_at": _text(created + timedelta(minutes=1)),
                         "lock_version": "3" if n < LOST else "2"}
            changes += [("articles", "I", article, created), ("articles", "U", published, created + timedelta(minutes=1))]
        for n in range(2):
            changes.append(("users", "I", {"id": f"profile/demo-{n}", "name": f"Demo {n}", "user_role": "writer",
                                           "created_at": _text(self.hour)}, self.hour + timedelta(minutes=30)))
        base = Lsn.parse("0/D0000000").value
        return [ChangeRecord(Lsn(base + 100 * i), Lsn(base + 100 * i + 50), moment, 9000 + i, op, "public", table, row,
                             end_lsn=Lsn(base + 100 * i + 60))
                for i, (table, op, row, moment) in enumerate(changes)]

    def write(self) -> str:
        """Deletes what an earlier demo left under the demo prefix and writes the batch of the current
        contract, so the gate fails for the two planned breaks only; returns the hour label."""
        self.raw.store.delete(self.raw.store.keys(f"{self.raw.prefix}/"))
        self.raw.write_hour(self.hour, self.records())
        return hour_label(self.hour)


def _text(moment: datetime) -> str:
    """Returns a time as PostgreSQL prints a timestamptz."""
    return moment.strftime("%Y-%m-%d %H:%M:%S+00")
