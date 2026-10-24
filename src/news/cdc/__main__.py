"""Command line of CDC (plan 5.2–5.7): make cdc-setup, cdc-status, cdc-peek, cdc-advance, cdc-raw, cdc-gate-demo,
lake-history, lake-sql.

setup creates the role lake_cdc as the server admin (POSTGRES_USER) and then the slot as lake_cdc;
the slot commands log in as lake_cdc only; raw reads the lake bucket on MinIO. Passwords come from
the environment and are never printed.
"""

import argparse
import io
import json
import os
import sys
from collections import Counter
from collections.abc import Mapping, Sequence

import psycopg
import pyarrow.parquet as pq

from news.airflow_client import AirflowClient
from news.cdc.demo import DEMO_PREFIX, BadBatch
from news.cdc.lsn import Lsn
from news.cdc.pgoutput import ChangeRecord, DecodeError, PgOutputDecoder
from news.cdc.raw import RAW_PREFIX, RawChangeWriter
from news.cdc.role import CdcRole
from news.cdc.slot import ReplicationSlot, SlotMissingError, SlotState, WalMessage
from news.clean import CleanArticlesTable, CleanCatalog
from news.config import NEWSROOM_DATABASE, MissingSettingError, PostgresSettings
from news.features.author_stats import AuthorStatsTable
from news.lake import S3Store
from news.sections import SectionMap


class SlotCli:
    """Runs one command against the slot and prints a short report; the slot and role are injected."""

    def __init__(self, slot: ReplicationSlot, role: CdcRole | None = None, out=sys.stdout) -> None:
        """Takes the slot, the role (needed by setup only) and the output stream."""
        self.slot = slot
        self.role = role
        self.out = out

    def setup(self, password: str) -> None:
        """Ensures the role, then the slot, and prints the slot state."""
        created = self.role.ensure(password)
        self._say(f"role {self.role.name}: {'created' if created else 'updated'}")
        self._say(f"slot {self.slot.name}: {'created' if self.slot.create() else 'exists'}")
        self.status()

    def status(self) -> None:
        """Prints the slot's position, activity and lag."""
        state = self.slot.state()
        if state is None:
            raise SlotMissingError(f"slot {self.slot.name} does not exist: run make cdc-setup")
        self._say(_describe(state))

    def peek(self, limit: int | None, decode: bool = False) -> None:
        """Prints every pending message (lsn, xid, type, size) and a summary, without consuming;
        with decode, prints one line per decoded change instead of the messages."""
        messages = self.slot.peek(limit=limit)
        if decode:
            for record in PgOutputDecoder().decode(messages):
                self._say(_record_line(record))
        for message in [] if decode else messages:
            self._say(f"{message.lsn!s:>14}  xid {message.xid:<8} {message.kind}  {len(message.data):>6} B")
        kinds = Counter(message.kind for message in messages)
        summary = ", ".join(f"{kind}={count}" for kind, count in sorted(kinds.items())) or "nothing pending"
        self._say(f"{len(messages)} messages, {kinds.get('C', 0)} transactions: {summary}")

    def advance(self, to: Lsn | None) -> None:
        """Moves the slot to the given LSN, or past everything pending now, and prints the new state."""
        target = to or _last(self.slot.peek())
        if target is None:
            self._say("nothing pending: the slot stays where it is")
            return
        self._say(f"advanced to {self.slot.advance(target)}")
        self.status()

    def _say(self, line: str) -> None:
        """Writes one line to the output."""
        print(line, file=self.out)


class RawCli:
    """Shows what extract wrote: the hours in raw with their row counts, or the changes of one hour."""

    def __init__(self, raw: RawChangeWriter, out=sys.stdout) -> None:
        """Takes the raw writer (its store and prefix) and the output stream."""
        self.raw = raw
        self.out = out

    def show(self, hour: str | None) -> None:
        """Without hour: one line per manifest. With hour (YYYY-MM-DDTHH): one line per change."""
        if hour is None:
            for key in self.raw.store.keys(f"{self.raw.prefix}/_manifests/"):
                manifest = json.loads(self.raw.store.get(key))
                counts = ", ".join(f"{table}={info['rows']}" for table, info in manifest["tables"].items()) or "no changes"
                print(f"{key.rsplit('/', 1)[1].removesuffix('.json'):<22} {counts}", file=self.out)
            return
        keys = [k for k in self.raw.store.keys(f"{self.raw.prefix}/") if f"/hour={hour}/" in k]
        for key in keys:
            for row in pq.read_table(io.BytesIO(self.raw.store.get(key))).to_pylist():
                fields = " ".join(f"{n}={row[n]}" for n in ("id", "status", "suggested_section", "section_id") if row.get(n))
                print(f"{row['_commit_ts']:%H:%M:%S} {row['_op']} {key.split('/')[2]:<9} {fields}", file=self.out)
        if not keys:
            print(f"no changes in hour {hour}", file=self.out)


class CleanCli:
    """Reads the lakehouse through DuckDB: the versions of one article, or any query over clean.articles
    and features.author_stats."""

    def __init__(self, catalog: CleanCatalog, out=sys.stdout) -> None:
        """Takes the catalog with clean.articles and the output stream."""
        self.catalog = catalog
        self.out = out

    def history(self, article_id: str) -> None:
        """Prints one line per version of the article, oldest first; the last one, the current state,
        is marked *."""
        versions = self.catalog.history(article_id)
        for number, v in enumerate(versions, 1):
            print(f"{'*' if number == len(versions) else ' '} {v['lsn']:<12} {v['op']} {v['status'] or '-':<9} "
                  f"section={v['section_id'] or '-':<12} lock={v['lock_version']} "
                  f"{v['valid_from']:%Y-%m-%d %H:%M:%S} → {f'{v['valid_to']:%Y-%m-%d %H:%M:%S}' if v['valid_to'] else 'now':<19}"
                  f"  [event_date={v['event_date']} ingested={v['ingested_hour']}]{' deleted' if v['is_deleted'] else ''}",
                  file=self.out)
        if not versions:
            print(f"no versions of {article_id} in clean.articles", file=self.out)

    def sql(self, query: str) -> None:
        """Prints the rows of a query, one dict per line."""
        for row in self.catalog.rows(query):
            print(row, file=self.out)


def gate_demo(env: Mapping[str, str], out=sys.stdout) -> int:
    """Writes the broken batch to raw/_demo_bad, triggers newsroom_cdc_hourly on it as the admin of
    Airflow, waits and prints the run's state; 0 when the gate failed as it should."""
    hour = BadBatch(S3Store.from_env(env)).write()
    airflow = AirflowClient(f"http://localhost:{env.get('AIRFLOW_PORT', '8083')}")
    airflow.login(env.get("AIRFLOW_ADMIN_USER", "admin"), env["AIRFLOW_ADMIN_PASSWORD"])
    run = airflow.wait(airflow.trigger("newsroom_cdc_hourly", {"demo_prefix": DEMO_PREFIX, "demo_hour": hour}), timeout=180)
    print(f"{run.run_id}: {run.state} (expected failed: validate stops the broken batch {DEMO_PREFIX} hour={hour})", file=out)
    return 0 if run.state == "failed" else 1


def _last(messages: Sequence[WalMessage]) -> Lsn | None:
    """Returns the LSN of the last message, or None for an empty batch."""
    return messages[-1].lsn if messages else None


def _record_line(record: ChangeRecord) -> str:
    """Returns one line about a change: commit time, op, table, key columns, text size and what was resent."""
    row = record.row
    keys = " ".join(f"{name}={row[name]}" for name in ("id", "status", "suggested_section", "section_id") if row.get(name))
    body = f" body={len(row['body'])} chars" if row.get("body") is not None else ""
    filled = f" (from old row: {', '.join(record.unchanged)})" if record.unchanged else ""
    return f"{record.commit_ts:%Y-%m-%d %H:%M:%S}  {record.op} {record.table:<9} {keys}{body}{filled}  [{', '.join(row)}]"


def _describe(state: SlotState) -> str:
    """Returns one line about the slot: plugin, database, position, lag and WAL status."""
    return (
        f"{state.name}: plugin {state.plugin}, database {state.database}, confirmed {state.confirmed_flush}, "
        f"lag {state.lag_bytes} B, wal {state.wal_status}, {'active' if state.active else 'idle'}"
    )


def main(argv: Sequence[str] | None = None) -> int:
    """Parses the command, builds the slot from LAKE_CDC_PASSWORD (and the admin from POSTGRES_* for
    setup), runs it and returns the exit code."""
    parser = argparse.ArgumentParser(prog="python -m news.cdc", description=__doc__.splitlines()[0])
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("setup", help="create or update the role and create the slot")
    commands.add_parser("status", help="position and lag of the slot")
    peek = commands.add_parser("peek", help="pending pgoutput messages, without consuming them")
    peek.add_argument("--limit", type=int, help="stop after this many changes")
    peek.add_argument("--decode", action="store_true", help="print the decoded changes instead of the messages")
    advance = commands.add_parser("advance", help="move the slot past the pending messages")
    advance.add_argument("--to", type=Lsn.parse, help="target LSN instead of the last pending message")
    raw = commands.add_parser("raw", help="hours extract wrote to raw, or the changes of one hour")
    raw.add_argument("--hour", help="YYYY-MM-DDTHH, e.g. 2026-11-29T15")
    history = commands.add_parser("history", help="versions of one article in clean.articles")
    history.add_argument("article_id")
    query = commands.add_parser("sql", help="a DuckDB query over clean.articles and features.author_stats")
    query.add_argument("query")
    commands.add_parser("gate-demo", help="write the broken demo batch and run the DAG on it (the gate fails)")
    args = parser.parse_args(argv)

    try:
        if args.command in ("history", "sql"):
            catalog = CleanCatalog(CleanArticlesTable.from_env(os.environ))
            catalog.attach("features.author_stats", AuthorStatsTable.from_env(SectionMap.load().classes, os.environ))
            cli = CleanCli(catalog)
            cli.history(args.article_id) if args.command == "history" else cli.sql(args.query)
            return 0
        if args.command == "gate-demo":
            return gate_demo(os.environ)
        if args.command == "raw":
            RawCli(RawChangeWriter(S3Store.from_env(os.environ), RAW_PREFIX)).show(args.hour)
            return 0
        cdc = PostgresSettings.cdc_from_env(os.environ)
        slot = ReplicationSlot(lambda: psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True))
        role = None
        if args.command == "setup":
            admin = PostgresSettings.from_env(os.environ)
            role = CdcRole(lambda: psycopg.connect(admin.conninfo(NEWSROOM_DATABASE)))
        cli = SlotCli(slot, role)
        if args.command == "setup":
            cli.setup(os.environ["LAKE_CDC_PASSWORD"])
        elif args.command == "status":
            cli.status()
        elif args.command == "peek":
            cli.peek(args.limit, args.decode)
        else:
            cli.advance(args.to)
    except (MissingSettingError, SlotMissingError, DecodeError, ValueError) as error:
        print(f"error: {error}", file=sys.stderr)
        return 1
    except psycopg.Error as error:
        print(f"error: PostgreSQL: {type(error).__name__}: {str(error).strip().splitlines()[0]}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
