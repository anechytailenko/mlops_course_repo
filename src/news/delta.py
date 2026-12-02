"""A partitioned Delta table on MinIO (design 5.2, "Partitions").

clean.articles and features.author_stats are partitioned by the day of the event (event_date) and
are two instances of this repository with their own schema. Two ways to write, both idempotent:
overwrite replaces one whole partition by predicate (the replaceWhere of Delta; features), merge
inserts only rows whose key is not in the table yet (clean: a version never changes, so a rerun
inserts nothing).
"""

from collections.abc import Mapping, Sequence

import pyarrow as pa
from deltalake import DeltaTable, write_deltalake


class PartitionedDeltaTable:
    """Repository over one Delta table with one string partition column: overwrite one partition,
    merge new rows by key, list partitions, count rows, read as Arrow."""

    def __init__(self, uri: str, schema: pa.Schema, partition: str, storage_options: Mapping[str, str] | None = None) -> None:
        """Takes the table location (s3://… or a local folder in tests), its schema, the partition
        column and the storage options."""
        self.uri = uri
        self.schema = schema
        self.partition = partition
        self.storage_options = dict(storage_options or {})

    def exists(self) -> bool:
        """Returns whether the Delta table has been created."""
        return DeltaTable.is_deltatable(self.uri, storage_options=self.storage_options)

    def partitions(self) -> set[str]:
        """Returns the partition values present in the table."""
        return {p[self.partition] for p in self._table().partitions()} if self.exists() else set()

    def overwrite(self, value: str, rows: pa.Table) -> int:
        """Replaces partition value with rows (all rows must carry that value) and returns the row
        count. Rerunning with the same rows leaves the same rows: the step is idempotent."""
        if rows.num_rows and set(rows.column(self.partition).to_pylist()) != {value}:
            raise ValueError(f"every row must belong to partition {self.partition}={value}")
        write_deltalake(self.uri, rows.cast(self.schema), mode="overwrite", predicate=f"{self.partition} = '{value}'",
                        partition_by=[self.partition], storage_options=self.storage_options)
        return rows.num_rows

    def overwrite_many(self, values: Sequence[str], rows: pa.Table) -> int:
        """Replaces the partitions values with rows in one commit (rows must belong to them; a value
        without rows is emptied) and returns the row count. Idempotent like overwrite."""
        if not values:
            return 0
        if rows.num_rows and not set(rows.column(self.partition).to_pylist()) <= set(values):
            raise ValueError(f"every row must belong to one of the partitions {self.partition} in {list(values)[:3]}…")
        listed = ", ".join(f"'{v}'" for v in sorted(values))
        write_deltalake(self.uri, rows.cast(self.schema), mode="overwrite", predicate=f"{self.partition} IN ({listed})",
                        partition_by=[self.partition], storage_options=self.storage_options)
        return rows.num_rows

    def merge(self, rows: pa.Table, keys: tuple[str, ...]) -> int:
        """Inserts the rows whose (partition, keys) the table does not hold yet and returns how many
        were inserted; existing rows are never updated. The partition column in the condition lets
        Delta read only the partitions of rows."""
        rows = rows.cast(self.schema)
        if not rows.num_rows:
            return 0
        if not self.exists():
            write_deltalake(self.uri, rows, mode="append", partition_by=[self.partition], storage_options=self.storage_options)
            return rows.num_rows
        condition = " AND ".join(f"t.{k} = s.{k}" for k in (self.partition, *keys))
        metrics = (self._table().merge(rows, predicate=condition, source_alias="s", target_alias="t")
                   .when_not_matched_insert_all().execute())
        return int(metrics["num_target_rows_inserted"])

    def count_where(self, column: str, value: str) -> int:
        """Returns the number of rows whose column equals value (any column, not only the partition)."""
        if not self.exists():
            return 0
        return self._table().to_pyarrow_table(filters=[(column, "=", value)], columns=[column]).num_rows

    def count(self, value: str | None = None) -> int:
        """Returns the number of rows, in one partition or in the whole table."""
        if not self.exists():
            return 0
        filters = [(self.partition, "=", value)] if value else None
        return self._table().to_pyarrow_table(filters=filters, columns=[self.partition]).num_rows

    def version(self) -> int:
        """Returns the version of the Delta table (one per commit), or -1 before the first write."""
        return self._table().version() if self.exists() else -1

    def arrow(self) -> object:
        """Returns the current version as a pyarrow dataset for DuckDB, or an empty table of the
        schema before the first write."""
        return self._table().to_pyarrow_dataset() if self.exists() else self.schema.empty_table()

    def _table(self) -> DeltaTable:
        """Opens the latest version of the Delta table."""
        return DeltaTable(self.uri, storage_options=self.storage_options)
