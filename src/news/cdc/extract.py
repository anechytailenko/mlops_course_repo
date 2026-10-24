"""The extract task of newsroom_cdc_hourly: slot → decoded changes → raw, then advance (design 5.2; plan 5.4).

For the run's hour [start, end):
1. the hour's manifest exists → nothing is read (a rerun, or the hour was written by a later run);
2. no snapshot in raw yet → the current rows of the tables are written as version 0;
3. peek the slot, decode, keep the transactions committed before end (WAL order), and write each
   commit hour that is not yet in raw, the run's hour always (an empty hour gets a manifest);
4. only when every partition of the batch is in raw, advance the slot to the batch's last end LSN.
Transactions committed after end stay in the slot for the next run.
"""

import os
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field
from datetime import datetime, timedelta

import psycopg

from news.cdc.pgoutput import ChangeRecord, PgOutputDecoder
from news.cdc.raw import RawChangeWriter, hour_label, hour_of
from news.cdc.slot import ReplicationSlot
from news.cdc.snapshot import TableSnapshot
from news.config import NEWSROOM_DATABASE, PostgresSettings
from news.lake import S3Store

HOUR = timedelta(hours=1)


class SlotLostError(RuntimeError):
    """The slot had to be created although raw already holds history: the WAL in between is gone,
    so raw would have a silent gap. Reset the lakehouse with Init instead."""


@dataclass(frozen=True)
class ExtractReport:
    """What one extract did; returned to Airflow as the task's XCom."""

    hour: str
    skipped: bool
    snapshot_rows: int = 0
    hours_written: dict[str, int] = field(default_factory=dict)
    pending_after: int = 0
    advanced_to: str | None = None

    def summary(self) -> dict:
        """Returns the report as a plain dict for XCom and the task log."""
        return {"hour": self.hour, "skipped": self.skipped, "snapshot_rows": self.snapshot_rows,
                "hours_written": self.hours_written, "pending_after": self.pending_after, "advanced_to": self.advanced_to}


class CdcExtractor:
    """Runs extract for one data interval; the slot, raw writer, snapshot and decoder are injected."""

    def __init__(self, slot: ReplicationSlot, raw: RawChangeWriter, snapshot: TableSnapshot,
                 decoder: Callable[[], PgOutputDecoder] = PgOutputDecoder) -> None:
        """Takes the slot, the raw writer, the snapshot reader and a factory of decoders."""
        self.slot = slot
        self.raw = raw
        self.snapshot = snapshot
        self.decoder = decoder

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ) -> "CdcExtractor":
        """Builds the extractor of the real pipeline: lake_cdc on newsroom, bucket lake on MinIO."""
        cdc = PostgresSettings.cdc_from_env(env)

        def connect() -> psycopg.Connection:
            """Opens an autocommit connection of lake_cdc to newsroom."""
            return psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True)

        return cls(ReplicationSlot(connect), RawChangeWriter(S3Store.from_env(env)), TableSnapshot(connect))

    def run(self, start: datetime, end: datetime) -> ExtractReport:
        """Extracts the interval [start, end), one UTC hour; ValueError for any other interval."""
        _check_interval(start, end)
        if self.raw.has_hour(start):
            return ExtractReport(hour_label(start), skipped=True)
        created = self.slot.create()
        snapshot_rows = 0
        if not self.raw.has_snapshot():
            snapshot_rows = sum(t["rows"] for t in self.raw.write_snapshot(self.snapshot.take())["tables"].values())
        elif created:
            raise SlotLostError(f"slot {self.slot.name} was missing but raw has history: run Init to reset the lakehouse")
        upto = self.slot.current_lsn()
        records = list(self.decoder().decode(self.slot.peek(upto=upto)))
        batch = _committed_before(records, end)
        by_hour: dict[datetime, list[ChangeRecord]] = {hour_of(start): []}
        for record in batch:
            by_hour.setdefault(hour_of(record.commit_ts), []).append(record)
        written = {}
        for hour in sorted(by_hour):
            if not self.raw.has_hour(hour):
                written[hour_label(hour)] = self.raw.write_hour(hour, by_hour[hour])["rows"]
        advanced = None
        if len(batch) == len(records):
            advanced = str(self.slot.advance(max([upto, *(record.end_lsn for record in batch)])))
        elif batch:
            advanced = str(self.slot.advance(max(record.end_lsn for record in batch)))
        return ExtractReport(hour_label(start), skipped=False, snapshot_rows=snapshot_rows, hours_written=written,
                             pending_after=len(records) - len(batch), advanced_to=advanced)


def _committed_before(records: list[ChangeRecord], end: datetime) -> list[ChangeRecord]:
    """Returns the records of the leading transactions committed before end, whole transactions
    only, stopping at the first one committed at or after end (WAL order is commit order)."""
    batch = []
    for record in records:
        if record.commit_ts >= end:
            break
        batch.append(record)
    return batch


def _check_interval(start: datetime, end: datetime) -> None:
    """Accepts only an aware, hour-aligned interval of one hour (CronDataIntervalTimetable @hourly)."""
    if start is None or end is None:
        raise ValueError("extract needs a data interval: trigger the DAG with a logical date")
    if start.tzinfo is None or end - start != HOUR or hour_of(start) != start:
        raise ValueError(f"interval must be one UTC hour, got [{start}, {end})")

