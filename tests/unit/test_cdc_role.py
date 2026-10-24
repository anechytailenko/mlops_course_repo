"""Unit tests of news.cdc.role: least privilege of lake_cdc, idempotence, and the columns of users."""

import re
from pathlib import Path
from typing import Self

import pytest

from news.cdc.role import CdcRole
from news.config import CDC_USERS_COLUMNS

MIGRATION = Path(__file__).parents[2] / "services/article-service/migrations/00001_newsroom_schema.sql"


class FakeAdmin:
    """Plays an admin connection: says whether the role exists and records the statements sent."""

    def __init__(self, exists: bool) -> None:
        """Takes whether pg_roles already has the role."""
        self.exists = exists
        self.sent: list[str] = []

    def __enter__(self) -> Self:
        """Opens the fake connection."""
        return self

    def __exit__(self, *exc: object) -> None:
        """Closes the fake connection (a real one commits here)."""

    def execute(self, query: object, params: tuple = ()) -> "FakeAdmin":
        """Records the statement as text."""
        self.sent.append(query if isinstance(query, str) else query.as_string())
        return self

    def fetchone(self) -> tuple | None:
        """Answers the pg_roles lookup."""
        return (1,) if self.exists else None


def run(exists: bool, password: str = "pa'ss") -> tuple[bool, list[str]]:
    """Runs ensure on a fake admin and returns its result and the statements after the lookup."""
    admin = FakeAdmin(exists)
    created = CdcRole(lambda: admin).ensure(password)
    return created, admin.sent[1:]


def test_new_role_can_replicate_and_read_but_not_much_else() -> None:
    """CREATE ROLE with LOGIN REPLICATION and no superuser, database or role powers."""
    created, sent = run(exists=False)
    assert created is True
    assert sent[0].startswith('CREATE ROLE "lake_cdc" WITH LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE')


def test_existing_role_gets_the_new_password() -> None:
    """A second run alters the role, so a changed LAKE_CDC_PASSWORD takes effect (like make seed)."""
    created, sent = run(exists=True)
    assert created is False and sent[0].startswith('ALTER ROLE "lake_cdc"')


def test_password_is_quoted_as_a_literal() -> None:
    """A quote in the password cannot end the statement: it is doubled inside one literal."""
    _, sent = run(exists=False, password="x' SUPERUSER --")
    assert sent[0].endswith("PASSWORD 'x'' SUPERUSER --'")


def test_grants_are_read_only_and_skip_password_hash() -> None:
    """Old grants are revoked first; then SELECT on articles and sections and only the published
    columns of users. No INSERT, UPDATE, DELETE and no password_hash anywhere."""
    _, sent = run(exists=True)
    grants = sent[1:]
    assert grants[2] == 'REVOKE ALL ON ALL TABLES IN SCHEMA public FROM "lake_cdc"'
    assert grants[3] == 'GRANT SELECT ON "articles", "sections" TO "lake_cdc"'
    assert grants[4] == 'GRANT SELECT ("id", "name", "role", "created_at") ON users TO "lake_cdc"'
    text = " ".join(grants)
    assert "password_hash" not in text
    assert not re.search(r"\b(INSERT|UPDATE|DELETE|TRUNCATE)\b", text)


def test_users_columns_match_the_publication() -> None:
    """The role may read exactly the users columns that the publication newsroom_cdc streams."""
    published = re.search(r"FOR TABLE articles, users \(([^)]*)\)", MIGRATION.read_text()).group(1)
    assert tuple(column.strip() for column in published.split(",")) == CDC_USERS_COLUMNS


def test_empty_password_is_refused() -> None:
    """Without LAKE_CDC_PASSWORD nothing is sent."""
    admin = FakeAdmin(exists=False)
    with pytest.raises(ValueError, match="LAKE_CDC_PASSWORD"):
        CdcRole(lambda: admin).ensure("")
    assert admin.sent == []
