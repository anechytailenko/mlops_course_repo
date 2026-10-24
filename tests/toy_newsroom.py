"""The toy example of the data model (design 5.2; section 21.7 of the lab-2 notes) as clean.articles
versions: author profile/richard-partington with four articles from earlier in November (3 business,
1 politics), article A (published business, rewritten as politics, then a typo fix) and article B
(published arts, then only the section corrected to screen)."""

from datetime import UTC, datetime

import pyarrow as pa

from news.clean import ARTICLES_SCHEMA, SNAPSHOT, CleanArticlesTable

AUTHOR = "profile/richard-partington"
A = "business/2026/nov/27/burnham-funding-gap"
B = "film/2026/nov/27/review"


def at(day: int, hour: int = 0, minute: int = 0, month: int = 11) -> datetime:
    """Returns a UTC time in 2026."""
    return datetime(2026, month, day, hour, minute, tzinfo=UTC)


def version(article: str, version_id: int, op: str, valid_from: datetime, status: str, section: str | None = None,
            published_at: datetime | None = None, suggested: str | None = None, suggested_at: datetime | None = None,
            body: str = "text", author: str = AUTHOR, hour: str | None = None) -> dict:
    """Returns one row of clean.articles: valid_from is the event time and gives event_date; it was
    committed at the same moment and ingested with that hour unless hour (such as snapshot) is given."""
    return {
        "article_id": article, "version_id": version_id, "commit_lsn": version_id, "lsn": f"0/{version_id:X}", "op": op,
        "valid_from": valid_from, "is_deleted": op == "D", "author_id": author, "status": status, "headline": "headline",
        "standfirst": "", "body": body, "suggested_section": suggested, "suggestion_model_version": "v1" if suggested else None,
        "suggestion_shown": True if suggested else None, "suggested_at": suggested_at, "section_id": section,
        "published_by": "admin" if status == "published" else None, "published_at": published_at, "lock_version": 1,
        "created_at": valid_from, "updated_at": valid_from, "committed_at": valid_from,
        "ingested_hour": hour or valid_from.strftime("%Y-%m-%dT%H"), "replayed": False,
        "event_date": valid_from.date().isoformat(),
    }


def earlier() -> list[dict]:
    """The author's four articles published before the story, from the initial snapshot."""
    sections = ["business", "business", "business", "politics"]
    return [version(f"old/{n}", n, "S", at(20, 9), "published", s, published_at=at(10 + n, 9), suggested=s,
                    suggested_at=at(10 + n, 8), hour=SNAPSHOT) for n, s in enumerate(sections, 1)]


def story() -> list[dict]:
    """The versions of A and B in commit order (version_id as in the notes)."""
    return [
        version(A, 101, "I", at(27, 10, 5), "draft"),
        version(A, 102, "U", at(27, 10, 6), "draft", suggested="business", suggested_at=at(27, 10, 6)),
        version(A, 103, "U", at(27, 11, 47), "published", "business", at(27, 11, 47), "business", at(27, 10, 6), body="a1"),
        version(A, 104, "U", at(28, 9, 10), "published", "politics", at(27, 11, 47), "business", at(27, 10, 6), body="a2"),
        version(A, 105, "U", at(28, 9, 30), "published", "politics", at(27, 11, 47), "business", at(27, 10, 6), body="a2 fixed"),
        version(B, 201, "I", at(27, 14, 0), "draft"),
        version(B, 202, "U", at(27, 14, 1), "draft", suggested="arts", suggested_at=at(27, 14, 1)),
        version(B, 203, "U", at(27, 15, 30), "published", "arts", at(27, 15, 30), "arts", at(27, 14, 1), body="b1"),
        version(B, 204, "U", at(28, 10, 15), "published", "screen", at(27, 15, 30), "arts", at(27, 14, 1), body="b1"),
    ]


def load(table: CleanArticlesTable, rows: list[dict]) -> CleanArticlesTable:
    """Adds the rows to clean.articles as load would and returns the table."""
    table.add(pa.Table.from_pylist(rows, schema=ARTICLES_SCHEMA))
    return table


def by_hour(rows: list[dict]) -> dict[str, pa.Table]:
    """Groups rows by their hour partition as tables of ARTICLES_SCHEMA, ready for overwrite."""
    hours: dict[str, list[dict]] = {}
    for row in rows:
        hours.setdefault(row["ingested_hour"], []).append(row)
    return {hour: pa.Table.from_pylist(group, schema=ARTICLES_SCHEMA) for hour, group in hours.items()}
