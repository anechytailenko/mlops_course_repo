"""The raw layer of CDC: decoded changes as Parquet, one partition per table and commit hour (design 5.2).

    raw/newsroom/<table>/hour=YYYY-MM-DDTHH/changes.parquet   the hour's changes of one table
    raw/newsroom/_manifests/hour=YYYY-MM-DDTHH.json          written last: the hour is complete
    raw/newsroom/<table>/snapshot/rows.parquet               the initial snapshot (op S)
    raw/newsroom/_manifests/snapshot.json

Every object is written once (S3Store.put_once). A table without changes in an hour has no file;
the manifest still exists, so "this hour is in raw" is always one key. Columns: _lsn, _end_lsn,
_commit_ts, _xid, _op, _unchanged, then the table's columns as the text PostgreSQL sent.
"""

import io
import json
from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime

import pyarrow as pa
import pyarrow.parquet as pq

from news.cdc.lsn import Lsn
from news.cdc.pgoutput import ChangeRecord, Row
from news.lake import ObjectStore

RAW_PREFIX = "raw/newsroom"
PARQUET = "application/vnd.apache.parquet"
META_COLUMNS = ("_lsn", "_end_lsn", "_commit_ts", "_xid", "_op", "_unchanged")


def hour_label(hour: datetime) -> str:
    """Returns the partition label of an hour in UTC, e.g. 2026-11-29T15."""
    return hour.astimezone(UTC).strftime("%Y-%m-%dT%H")


def hour_of(moment: datetime) -> datetime:
    """Returns the start of the UTC hour that contains moment."""
    return moment.astimezone(UTC).replace(minute=0, second=0, microsecond=0)


@dataclass(frozen=True)
class SnapshotRows:
    """The rows of every table at one moment: the LSN and time it was read, and the rows per table."""

    lsn: Lsn
    taken_at: datetime
    tables: Mapping[str, list[Row]]


class RawChangeWriter:
    """Writes and finds raw partitions in the lake (Repository over ObjectStore)."""

    def __init__(self, store: ObjectStore, prefix: str = RAW_PREFIX) -> None:
        """Takes the object store and the raw prefix (tests use their own)."""
        self.store = store
        self.prefix = prefix.rstrip("/")

    def changes_key(self, table: str, hour: datetime) -> str:
        """Returns the key of one table's changes in one hour."""
        return f"{self.prefix}/{table}/hour={hour_label(hour)}/changes.parquet"

    def manifest_key(self, hour: datetime) -> str:
        """Returns the key of an hour's manifest."""
        return f"{self.prefix}/_manifests/hour={hour_label(hour)}.json"

    def snapshot_key(self, table: str) -> str:
        """Returns the key of one table's initial snapshot."""
        return f"{self.prefix}/{table}/snapshot/rows.parquet"

    @property
    def snapshot_manifest_key(self) -> str:
        """Returns the key of the snapshot manifest."""
        return f"{self.prefix}/_manifests/snapshot.json"

    def has_hour(self, hour: datetime) -> bool:
        """Returns whether the hour is complete in raw (its manifest exists)."""
        return self.store.exists(self.manifest_key(hour))

    def hours(self) -> list[str]:
        """Returns the labels of every complete raw hour (one with a manifest), oldest first."""
        prefix = f"{self.prefix}/_manifests/hour="
        return sorted(k.removeprefix(prefix).removesuffix(".json") for k in self.store.keys(prefix))

    def manifest(self, hour: datetime) -> dict | None:
        """Returns the hour's manifest, or None if the hour is not in raw."""
        data = self.store.get(self.manifest_key(hour))
        return json.loads(data) if data else None

    def read_hour(self, hour: datetime) -> dict[str, list[dict]]:
        """Returns the hour's changes per table as rows (meta and table columns), in WAL order."""
        label = f"/hour={hour_label(hour)}/changes.parquet"
        return {key.split("/")[-3]: pq.read_table(io.BytesIO(self.store.get(key))).to_pylist()
                for key in self.store.keys(f"{self.prefix}/") if key.endswith(label)}

    def read_snapshot(self, table: str) -> list[dict]:
        """Returns one table's rows of the initial snapshot (op S), empty if there is none."""
        data = self.store.get(self.snapshot_key(table))
        return pq.read_table(io.BytesIO(data)).to_pylist() if data else []

    def has_snapshot(self) -> bool:
        """Returns whether the initial snapshot is in raw."""
        return self.store.exists(self.snapshot_manifest_key)

    def write_hour(self, hour: datetime, records: Sequence[ChangeRecord]) -> dict:
        """Writes one Parquet file per table with changes in the hour, then the manifest, and
        returns the manifest. A file already there (a crash before the manifest) is kept."""
        by_table: dict[str, list[ChangeRecord]] = {}
        for record in records:
            if hour_of(record.commit_ts) != hour:
                raise ValueError(f"change committed at {record.commit_ts} is not in hour {hour_label(hour)}")
            by_table.setdefault(record.table, []).append(record)
        tables = {}
        for table, rows in sorted(by_table.items()):
            self.store.put_once(self.changes_key(table, hour), _parquet(_change_rows(rows)), PARQUET)
            tables[table] = {"rows": len(rows), "first_lsn": str(rows[0].lsn), "last_lsn": str(rows[-1].lsn)}
        manifest = {
            "hour": hour_label(hour),
            "tables": tables,
            "rows": sum(t["rows"] for t in tables.values()),
            "end_lsn": str(max(r.end_lsn for r in records)) if records else None,
            "written_at": datetime.now(UTC).isoformat(),
        }
        self.store.put_once(self.manifest_key(hour), _json(manifest), "application/json")
        return manifest

    def write_snapshot(self, snapshot: SnapshotRows) -> dict:
        """Writes each table's rows as version 0 (op S, LSN and time of the snapshot), then the manifest."""
        tables = {}
        for table, rows in sorted(snapshot.tables.items()):
            meta = {"_lsn": str(snapshot.lsn), "_end_lsn": str(snapshot.lsn), "_commit_ts": snapshot.taken_at,
                    "_xid": None, "_op": "S", "_unchanged": []}
            self.store.put_once(self.snapshot_key(table), _parquet([{**meta, **row} for row in rows]), PARQUET)
            tables[table] = {"rows": len(rows)}
        manifest = {"lsn": str(snapshot.lsn), "taken_at": snapshot.taken_at.isoformat(), "tables": tables}
        self.store.put_once(self.snapshot_manifest_key, _json(manifest), "application/json")
        return manifest


def _change_rows(records: Iterable[ChangeRecord]) -> list[dict]:
    """Returns one flat dict per change: the meta columns, then the row's columns."""
    return [
        {"_lsn": str(r.lsn), "_end_lsn": str(r.end_lsn), "_commit_ts": r.commit_ts, "_xid": r.xid,
         "_op": r.op, "_unchanged": list(r.unchanged), **r.row}
        for r in records
    ]


def _parquet(rows: list[dict]) -> bytes:
    """Encodes rows as Parquet: typed meta columns, every table column as a nullable string."""
    columns = list(dict.fromkeys(name for row in rows for name in row if name not in META_COLUMNS))
    schema = pa.schema(
        [pa.field("_lsn", pa.string()), pa.field("_end_lsn", pa.string()), pa.field("_commit_ts", pa.timestamp("us", "UTC")),
         pa.field("_xid", pa.int64()), pa.field("_op", pa.string()), pa.field("_unchanged", pa.list_(pa.string()))]
        + [pa.field(name, pa.string()) for name in columns]
    )
    buffer = io.BytesIO()
    pq.write_table(pa.Table.from_pylist(rows, schema=schema), buffer, compression="zstd")
    return buffer.getvalue()


def _json(document: dict) -> bytes:
    """Encodes a manifest as indented JSON."""
    return (json.dumps(document, indent=1) + "\n").encode()
