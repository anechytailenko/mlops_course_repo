"""entity_df: the training examples, one per label, before the author features are joined (design
5.2 "Data model", 5.3; plan 6.2). Not stored: training builds it, and Feast joins author_stats to
it point in time (training_dataset, plan 6.3).

Two sources give the same columns (ENTITY_COLUMNS):

* NewsroomExamples, from clean.articles: the labels of news.features.labels, one per article (its
  section and text at final_at = published_at + 24 h, design F4), only those final at the training
  time as_of. event_timestamp is when the model was asked (suggested_at, else published_at).
* CorpusExamples, the cold-start set from the Guardian corpus (design 5.2 "Corpus window"): every
  article first published in the window, with the class of its final section, from all
  partitions, the version with the latest lastModified per id. The text is prepared as
  newsroom-simulator prepares a draft (standfirst without HTML, at most 2000 characters), so the
  same article gives the same text_hash in both sources.
"""

import argparse
import hashlib
import html
import json
import re
import sys
from collections.abc import Iterator, Sequence
from dataclasses import dataclass
from datetime import UTC, date, datetime, timedelta
from pathlib import Path

import pandas as pd

from news.clean import CleanArticlesTable, CleanCatalog
from news.features.labels import STAFF_ID, labels_cte
from news.sections import SectionMap

ENTITY_COLUMNS = ["article_id", "version_id", "author_id", "event_timestamp", "headline", "standfirst",
                  "body", "text_hash", "label", "published_at", "final_at", "in_holdout"]
LABEL_FINAL_AFTER = timedelta(hours=24)
MAX_STANDFIRST = 2000
CORPUS_ROOT = Path("data/external/guardian")
_TAG = re.compile(r"<[^>]+>")


def text_hash(headline: str, standfirst: str, body: str) -> str:
    """Returns the sha256 of the text as news.features.labels computes it in DuckDB (lines joined by \\n)."""
    return hashlib.sha256(f"{headline}\n{standfirst}\n{body}".encode()).hexdigest()


def plain_text(markup: str) -> str:
    """Returns Guardian HTML as text: tags dropped, entities decoded, white space collapsed (the
    PlainText of newsroom-simulator)."""
    return " ".join(html.unescape(_TAG.sub(" ", markup)).split())


class NewsroomExamples:
    """entity_df from the final labels in clean.articles."""

    def __init__(self, clean: CleanArticlesTable) -> None:
        """Takes clean.articles."""
        self.clean = clean

    def build(self, as_of: datetime | None = None) -> pd.DataFrame:
        """Returns one row per article whose label is final at as_of (final_at <= as_of; every label
        when None), oldest example first."""
        query = f"""
            {labels_cte()}
            SELECT {", ".join(ENTITY_COLUMNS)} FROM labels
            WHERE $as_of IS NULL OR final_at <= $as_of
            ORDER BY event_timestamp, article_id
        """
        rows = CleanCatalog(self.clean).arrow(query, {"as_of": as_of}).to_pandas()
        return rows.assign(version_id=rows["version_id"].astype("Int64"))[ENTITY_COLUMNS]


@dataclass(frozen=True)
class ColdStartWindow:
    """Days of first publication that make the cold-start set: [start, end)."""

    start: date = date(2026, 7, 1)
    end: date = date(2026, 10, 1)

    def holds(self, first_published: datetime) -> bool:
        """Returns whether the article was first published in the window (UTC)."""
        return self.start <= first_published.astimezone(UTC).date() < self.end


class CorpusExamples:
    """entity_df of the cold-start set from the raw Guardian partitions (read only, written by Go)."""

    def __init__(self, root: Path, sections: SectionMap, window: ColdStartWindow | None = None) -> None:
        """Takes the corpus root (date=D/page-N.json), the section map and the window."""
        self.root = root
        self.sections = sections
        self.window = window or ColdStartWindow()

    def build(self) -> pd.DataFrame:
        """Returns one row per article in the window with a mapped section, oldest first."""
        latest: dict[str, tuple[str, dict]] = {}
        for result in self.results():
            modified = result.get("fields", {}).get("lastModified", "")
            if result["id"] not in latest or modified > latest[result["id"]][0]:
                latest[result["id"]] = (modified, result)
        rows = [row for _, result in latest.values() if (row := self.example(result)) is not None]
        frame = pd.DataFrame(rows, columns=ENTITY_COLUMNS)
        frame["version_id"] = frame["version_id"].astype("Int64")
        for column in ("event_timestamp", "published_at"):
            frame[column] = pd.to_datetime(frame[column], utc=True)
        return frame.sort_values(["event_timestamp", "article_id"], ignore_index=True)

    def results(self) -> Iterator[dict]:
        """Yields every search result of the complete partitions (those with _manifest.json)."""
        for partition in sorted(self.root.glob("date=*")):
            if (partition / "_manifest.json").exists():
                for page in sorted(partition.glob("page-*.json")):
                    yield from json.loads(page.read_text())["response"]["results"]

    def example(self, result: dict) -> dict | None:
        """Returns the entity row of one result, or None outside the window or the classes."""
        fields = result.get("fields", {})
        first = datetime.fromisoformat(fields.get("firstPublicationDate") or result["webPublicationDate"])
        label = self.sections.label(result["sectionId"])
        if label is None or not self.window.holds(first):
            return None
        headline = fields.get("headline") or result["webTitle"]
        standfirst = plain_text(fields.get("standfirst", ""))[:MAX_STANDFIRST]
        body = fields.get("bodyText", "")
        author = next((t["id"] for t in result.get("tags", []) if t.get("type") == "contributor"), STAFF_ID)
        return {"article_id": result["id"], "version_id": None, "author_id": author,
                "event_timestamp": first, "headline": headline, "standfirst": standfirst, "body": body,
                "text_hash": text_hash(headline, standfirst, body), "label": label, "published_at": first,
                "final_at": first + LABEL_FINAL_AFTER, "in_holdout": False}


PARITY_KEY = ["article_id", "text_hash", "label", "author_id", "event_timestamp"]


def parity(newsroom: pd.DataFrame, corpus: pd.DataFrame, window: ColdStartWindow | None = None) -> dict:
    """Compares the newsroom examples first published in the cold-start window with the corpus set
    (plan 5T, T6): both must hold the same articles with the same text, label, author and time.
    Returns counts and up to 5 ids of each kind of difference."""
    window = window or ColdStartWindow()
    inside = newsroom[newsroom.published_at.map(lambda t: window.holds(t.to_pydatetime()))]
    ours, theirs = inside.set_index("article_id"), corpus.set_index("article_id")
    common = ours.index.intersection(theirs.index)
    differs = [i for i in common if any(ours.at[i, c] != theirs.at[i, c] for c in PARITY_KEY[1:])]
    return {"newsroom": len(inside), "corpus": len(corpus), "same": len(common) - len(differs),
            "only_newsroom": sorted(ours.index.difference(theirs.index))[:5],
            "only_corpus": sorted(theirs.index.difference(ours.index))[:5],
            "only_newsroom_count": len(ours.index.difference(theirs.index)),
            "only_corpus_count": len(theirs.index.difference(ours.index)),
            "different": sorted(differs)[:5], "different_count": len(differs)}


def describe(frame: pd.DataFrame) -> str:
    """Returns a short summary: rows, period and rows per label."""
    if frame.empty:
        return "0 examples"
    period = f"{frame.event_timestamp.min():%Y-%m-%d %H:%M} → {frame.event_timestamp.max():%Y-%m-%d %H:%M}"
    labels = ", ".join(f"{k} {v}" for k, v in frame.label.value_counts().items())
    return f"{len(frame)} examples, {frame.author_id.nunique()} authors, {period}\n  by label: {labels}"


def main(argv: Sequence[str] | None = None) -> int:
    """Builds entity_df from newsroom (clean.articles on MinIO) or from the corpus and prints a summary."""
    import os

    parser = argparse.ArgumentParser(prog="python -m news.features.entity_df", description=__doc__.splitlines()[0])
    parser.add_argument("source", choices=["newsroom", "corpus", "parity"])
    parser.add_argument("--rows", type=int, default=5, help="examples to print")
    parser.add_argument("--as-of", type=utc_time, default=None,
                        help="training time: only articles with final_at <= it (newsroom; default: every final label)")
    args = parser.parse_args(argv)
    if args.source == "parity":
        print(parity(NewsroomExamples(CleanArticlesTable.from_env(os.environ)).build(),
                     CorpusExamples(CORPUS_ROOT, SectionMap.load()).build()))
        return 0
    if args.source == "newsroom":
        frame = NewsroomExamples(CleanArticlesTable.from_env(os.environ)).build(args.as_of)
    else:
        frame = CorpusExamples(CORPUS_ROOT, SectionMap.load()).build()
    print(describe(frame))
    columns = ["article_id", "version_id", "author_id", "event_timestamp", "label", "final_at"]
    print(frame[columns].head(args.rows).to_string(index=False) if not frame.empty else "")
    return 0


def utc_time(value: str) -> datetime:
    """Parses an ISO date or time from the command line; a naive value is UTC."""
    parsed = datetime.fromisoformat(value)
    return parsed.replace(tzinfo=UTC) if parsed.tzinfo is None else parsed


if __name__ == "__main__":
    sys.exit(main())
