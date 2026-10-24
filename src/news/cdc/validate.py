"""The quality gate of newsroom_cdc_hourly: validate the hour's raw changes before clean (design 5.2, 6.6; plan 5.5).

Two checks of what OLTP cannot see, because they are about the pipeline, not about one database row:

* schema: the contract between newsroom and the pipeline. Every expected column is present and every
  value parses as the type transform will cast it to (a migration that renames a column or changes
  its type, or a decoder that shifts values, breaks it). A new column is not an error: migrations
  only add columns (design 6.8); it is reported as a warning.
* continuity: no change was lost between OLTP and raw. Every edit and publication raises
  lock_version by 1 and the suggestion write leaves it unchanged, so within the hour an article's
  lock_version starts at 1 on INSERT and then never falls and never jumps by more than 1.

Status transitions, empty bodies or unknown sections are not checked: article-service and the
constraints of newsroom already enforce them, so such a rule could never fail on real data. More
than max_bad_share bad rows in the hour fails the run, so nothing reaches clean.
"""

import os
from collections import Counter
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field
from datetime import datetime

from news.cdc.lsn import Lsn
from news.cdc.raw import RAW_PREFIX, RawChangeWriter, hour_label
from news.lake import S3Store

MAX_BAD_SHARE = 0.05
OPS = frozenset({"I", "U", "D", "T", "S"})


def _timestamp(value: str) -> bool:
    """Returns whether value is a PostgreSQL timestamptz in text form with an offset."""
    return datetime.fromisoformat(value).tzinfo is not None


def _integer(value: str) -> bool:
    """Returns whether value is a PostgreSQL integer in text form."""
    return value.lstrip("-").isdigit()


def _one_of(*allowed: str) -> Callable[[str], bool]:
    """Returns a check that value is one of allowed (a text enum such as status)."""
    return lambda value: value in allowed


def _text(value: str) -> bool:
    """Accepts any text."""
    return True


BOOLEAN = _one_of("t", "f")
SCHEMA: Mapping[str, Mapping[str, Callable[[str], bool]]] = {
    "articles": {
        "id": _text, "author_id": _text, "status": _one_of("draft", "published"), "headline": _text,
        "standfirst": _text, "body": _text, "suggested_section": _text, "suggestion_model_version": _text,
        "suggestion_shown": BOOLEAN, "suggested_at": _timestamp, "section_id": _text, "published_by": _text,
        "published_at": _timestamp, "lock_version": _integer, "created_at": _timestamp, "updated_at": _timestamp,
        "replayed": BOOLEAN,
    },
    "users": {"id": _text, "name": _text, "role": _one_of("writer", "admin"), "created_at": _timestamp},
    "sections": {"id": _text, "name": _text, "active": BOOLEAN},
}
NOT_NULL: Mapping[str, frozenset[str]] = {
    "articles": frozenset({"id", "author_id", "status", "lock_version", "created_at", "updated_at", "replayed"}),
    "users": frozenset({"id", "name", "role", "created_at"}),
    "sections": frozenset({"id", "name", "active"}),
}
KEY_ONLY_DELETES: Mapping[str, frozenset[str]] = {
    "users": frozenset({"id"}),
    "sections": frozenset({"id"}),
}


class QualityGateError(RuntimeError):
    """More bad rows than allowed in one hour; carries the report."""

    def __init__(self, report: "ValidationReport") -> None:
        """Takes the failed report; the message names the share and the checks that fired."""
        checks = ", ".join(f"{check}={count}" for check, count in report.by_check.items())
        super().__init__(f"quality gate failed for hour {report.hour}: {report.bad} of {report.rows} rows bad "
                         f"({report.bad_share:.1%} > {report.max_bad_share:.0%}): {checks}")
        self.report = report


@dataclass(frozen=True)
class ValidationReport:
    """The outcome of the gate for one hour: bad rows per check, warnings and a few examples."""

    hour: str
    rows: int
    bad: int
    max_bad_share: float
    by_check: dict[str, int] = field(default_factory=dict)
    warnings: list[str] = field(default_factory=list)
    examples: list[str] = field(default_factory=list)

    @property
    def bad_share(self) -> float:
        """Returns bad / rows, 0 for an empty hour."""
        return self.bad / self.rows if self.rows else 0.0

    @property
    def passed(self) -> bool:
        """True when the bad share is within the limit."""
        return self.bad_share <= self.max_bad_share

    def summary(self) -> dict:
        """Returns the report as a plain dict for XCom and the task log."""
        return {"hour": self.hour, "rows": self.rows, "bad": self.bad, "bad_share": round(self.bad_share, 4),
                "max_bad_share": self.max_bad_share, "by_check": self.by_check, "warnings": self.warnings,
                "examples": self.examples, "passed": self.passed}


class SchemaCheck:
    """The contract between newsroom and the pipeline: expected columns, NOT NULL ones filled, and
    every value parsing as its type."""

    name = "schema"

    def __init__(self, schema: Mapping[str, Mapping[str, Callable[[str], bool]]] = SCHEMA,
                 not_null: Mapping[str, frozenset[str]] = NOT_NULL,
                 key_only_deletes: Mapping[str, frozenset[str]] = KEY_ONLY_DELETES) -> None:
        """Takes the expected columns with their type checks, the columns that must be filled, and
        the key of each table whose DELETE carries only its key (REPLICA IDENTITY DEFAULT: users and
        sections; articles is FULL, so its DELETE has the whole old row)."""
        self.schema = schema
        self.not_null = not_null
        self.key_only_deletes = key_only_deletes

    def new_columns(self, table: str, rows: list[dict]) -> list[str]:
        """Returns the columns of the file the contract does not know (a warning, not an error)."""
        known = set(self.schema.get(table, {})) | {name for name in rows[0] if name.startswith("_")}
        return sorted(set(rows[0]) - known) if rows and table in self.schema else []

    def problems(self, table: str, rows: list[dict]) -> dict[int, str]:
        """Returns the reason per bad row index: a missing column, an empty NOT NULL value, a value
        of the wrong type or an unknown _op. A table outside the contract is not checked."""
        columns = self.schema.get(table)
        if columns is None or not rows:
            return {}
        missing = sorted(set(columns) - set(rows[0]))
        found = {}
        for index, row in enumerate(rows):
            reasons = [f"missing column {', '.join(missing)}"] if missing else []
            if row.get("_op") not in OPS:
                reasons.append(f"op {row.get('_op')!r}")
            required = self._required(table, row.get("_op"))
            for name, parses in columns.items():
                value = row.get(name)
                if value is None:
                    if name in required and name not in missing:
                        reasons.append(f"{name} is NULL")
                elif not _safe(parses, value):
                    reasons.append(f"{name}={value[:40]!r} is not its type")
            if reasons:
                found[index] = "; ".join(reasons)
        return found

    def _required(self, table: str, op: object) -> frozenset[str]:
        """Returns the columns that must be filled for a row of op: none for a TRUNCATE, only the key
        for a DELETE of a key-only table, else the NOT NULL columns."""
        if op == "T":
            return frozenset()
        if op == "D" and table in self.key_only_deletes:
            return self.key_only_deletes[table]
        return self.not_null.get(table, frozenset())


class ContinuityCheck:
    """No change lost between OLTP and raw: per article, in WAL order, lock_version is 1 on INSERT
    and then grows by 0 (suggestion, delete) or 1 (edit, publication) from one change to the next."""

    name = "continuity"

    def problems(self, table: str, rows: list[dict]) -> dict[int, str]:
        """Returns the reason per row whose lock_version breaks the sequence of its article."""
        if table != "articles":
            return {}
        last: dict[str, int] = {}
        found = {}
        for index in sorted(range(len(rows)), key=lambda i: _lsn_key(rows[i].get("_lsn"))):
            row = rows[index]
            version = _version(row.get("lock_version"))
            if version is None or row.get("_op") not in ("I", "U", "D"):
                continue
            article = str(row.get("id"))
            before = last.get(article)
            if row["_op"] == "I" and version != 1:
                found[index] = f"insert with lock_version {version}"
            elif before is not None and not 0 <= version - before <= 1:
                found[index] = f"lock_version {before} -> {version}: {'a lost change' if version > before else 'went back'}"
            last[article] = version
        return found


class ChangeValidator:
    """Runs the schema and continuity checks on the rows of one hour and decides pass or fail."""

    def __init__(self, max_bad_share: float = MAX_BAD_SHARE, schema: SchemaCheck | None = None,
                 continuity: ContinuityCheck | None = None) -> None:
        """Takes the allowed share of bad rows and, for tests, other checks."""
        self.max_bad_share = max_bad_share
        self.schema = schema or SchemaCheck()
        self.continuity = continuity or ContinuityCheck()

    def check(self, hour: str, tables: Mapping[str, list[dict]]) -> ValidationReport:
        """Returns the report for the hour's rows per table; a row is bad if any check rejects it."""
        by_check: Counter[str] = Counter()
        warnings: list[str] = []
        examples: list[str] = []
        rows = bad = 0
        for table, table_rows in sorted(tables.items()):
            rows += len(table_rows)
            if new := self.schema.new_columns(table, table_rows):
                warnings.append(f"{table}: new columns {', '.join(new)}")
            found: dict[int, list[tuple[str, str]]] = {}
            for check in (self.schema, self.continuity):
                for index, why in check.problems(table, table_rows).items():
                    found.setdefault(index, []).append((check.name, why))
            for index, reasons in sorted(found.items()):
                bad += 1
                by_check.update({name for name, _ in reasons})
                if len(examples) < 5:
                    row = table_rows[index]
                    examples.append(f"{table} {row.get('id')} @ {row.get('_lsn')}: {'; '.join(why for _, why in reasons)}")
        return ValidationReport(hour, rows, bad, self.max_bad_share, dict(sorted(by_check.items())), warnings, examples)


def validate_hour(raw: RawChangeWriter, validator: ChangeValidator, hour: datetime) -> ValidationReport:
    """Reads the hour from raw and validates it; QualityGateError when it fails, LookupError when
    extract has not written the hour yet."""
    if not raw.has_hour(hour):
        raise LookupError(f"hour {hour_label(hour)} is not in {raw.prefix}: extract has not written it")
    report = validator.check(hour_label(hour), raw.read_hour(hour))
    if not report.passed:
        raise QualityGateError(report)
    return report


def validate_from_env(hour: datetime, prefix: str = RAW_PREFIX, env: Mapping[str, str] = os.environ) -> ValidationReport:
    """validate_hour on the lake bucket of MinIO under prefix (the demo batch uses its own); used by the DAG."""
    return validate_hour(RawChangeWriter(S3Store.from_env(env), prefix), ChangeValidator(), hour)


def _safe(parses: Callable[[str], bool], value: object) -> bool:
    """Returns parses(value), False for a value that is not text or makes the parser raise."""
    try:
        return isinstance(value, str) and parses(value)
    except ValueError:
        return False


def _version(value: object) -> int | None:
    """Returns lock_version as an int, None when it is missing or not a number (schema reports that)."""
    return int(value) if isinstance(value, str) and _integer(value) else None


def _lsn_key(value: object) -> int:
    """Sort key of an LSN in text form (numeric, never textual); unparsable values sort first."""
    try:
        return Lsn.parse(str(value)).value
    except ValueError:
        return -1
