"""Unit tests of news.features.entity_df: the toy example of section 21.7 from clean.articles, and
the cold-start set from the golden corpus partition."""

import json
import shutil
from datetime import UTC, date, datetime
from pathlib import Path

import pandas as pd
from toy_newsroom import A, B, at, earlier, load, story

from news.clean import CleanArticlesTable, CleanCatalog
from news.features.entity_df import (
    ENTITY_COLUMNS,
    ColdStartWindow,
    CorpusExamples,
    NewsroomExamples,
    parity,
    plain_text,
    text_hash,
)
from news.sections import SectionMap

GOLDEN = Path(__file__).resolve().parents[1] / "fixtures" / "guardian" / "partition"


def newsroom(tmp_path: Path, rows: list[dict]) -> NewsroomExamples:
    """Returns the builder over a local clean.articles holding rows."""
    table = CleanArticlesTable(str(tmp_path / "clean"))
    load(table, rows)
    return NewsroomExamples(table)


def test_the_toy_story_gives_one_example_per_article(tmp_path: Path) -> None:
    """A gives A105 (politics, the typo-fixed text: its last version before final_at), B gives B204
    (screen); the first sections business and arts are no examples."""
    frame = newsroom(tmp_path, story()).build()
    assert list(frame.columns) == ENTITY_COLUMNS
    assert [(r.article_id, r.version_id, r.label) for r in frame.itertuples()] == [(A, 105, "politics"), (B, 204, "screen")]
    assert list(frame.event_timestamp) == [at(27, 10, 6), at(27, 14, 1)]
    assert list(frame.final_at) == [at(28, 11, 47), at(28, 15, 30)]


def test_as_of_keeps_only_final_labels(tmp_path: Path) -> None:
    """Trained on 28.11 at 12:00, A is final (11:47) and B is not (15:30): the 4 earlier articles
    and A."""
    frame = newsroom(tmp_path, [*earlier(), *story()]).build(as_of=at(28, 12))
    assert [r.article_id for r in frame.itertuples() if not r.article_id.startswith("old/")] == [A]
    assert len(frame) == 5


def test_text_hash_is_the_same_in_python_and_duckdb(tmp_path: Path) -> None:
    """The corpus hashes in Python, the newsroom in DuckDB: one article must give one hash."""
    catalog = CleanCatalog(CleanArticlesTable(str(tmp_path / "none")))
    (row,) = catalog.rows("SELECT sha256(concat_ws(chr(10), 'Head', 'Stand – first', 'Body')) AS h")
    assert row["h"] == text_hash("Head", "Stand – first", "Body")


def test_plain_text_drops_tags_and_entities() -> None:
    """As PlainText of newsroom-simulator: <p>A &amp; <b>B</b></p> becomes A & B."""
    assert plain_text("<p>A &amp; <b>B</b>\n </p>") == "A & B"


def corpus_root(tmp_path: Path, edit: bool = False) -> Path:
    """Returns a corpus root with the golden partition, and with edit a later partition holding the
    first article again with a newer lastModified and a new headline."""
    root = tmp_path / "guardian"
    shutil.copytree(GOLDEN, root)
    if edit:
        page = json.loads((GOLDEN / "date=2026-10-23" / "page-1.json").read_text())
        first = page["response"]["results"][0]
        first["fields"]["lastModified"] = "2026-10-30T12:00:00Z"
        first["fields"]["headline"] = "Edited headline"
        page["response"]["results"] = [first]
        later = root / "date=2026-10-30"
        later.mkdir()
        (later / "page-1.json").write_text(json.dumps(page))
        (later / "_manifest.json").write_text("{}")
    return root


def test_corpus_rows_have_the_same_columns_and_mapped_labels(tmp_path: Path) -> None:
    """With a window around the golden day every mapped article is an example; excluded and
    unmapped sections are not; final_at is 24 h after publication and the author a contributor or staff."""
    sections = SectionMap.load()
    window = ColdStartWindow(date(2026, 1, 1), date(2027, 1, 1))
    frame = CorpusExamples(corpus_root(tmp_path), sections, window).build()
    results = list(CorpusExamples(corpus_root(tmp_path / "x"), sections, window).results())
    assert list(frame.columns) == ENTITY_COLUMNS and len(frame) == sum(sections.label(r["sectionId"]) is not None for r in results)
    assert set(frame.label) <= set(sections.classes) and (frame.final_at - frame.published_at == pd.Timedelta(hours=24)).all()
    assert frame.author_id.str.match(r"^(profile/|staff$)").all() and not frame.in_holdout.any()


def test_corpus_keeps_the_latest_version_and_the_window(tmp_path: Path) -> None:
    """An id in two partitions keeps the newer lastModified; the default window (July–September)
    leaves out articles first published later."""
    sections = SectionMap.load()
    wide = ColdStartWindow(date(2026, 1, 1), date(2027, 1, 1))
    root = corpus_root(tmp_path, edit=True)
    frame = CorpusExamples(root, sections, wide).build()
    assert frame.article_id.is_unique and "Edited headline" in set(frame.headline)
    default = CorpusExamples(root, sections).build()
    assert (default.event_timestamp < datetime(2026, 10, 1, tzinfo=UTC)).all()


def test_parity_counts_the_same_and_the_different(tmp_path: Path) -> None:
    """Two corpus articles; the newsroom has the first with the same text and a second with another
    label; an article outside the window does not count."""
    sections = SectionMap.load()
    wide = ColdStartWindow(date(2026, 1, 1), date(2027, 1, 1))
    corpus = CorpusExamples(corpus_root(tmp_path), sections, wide).build().head(2)
    newsroom = corpus.copy()
    newsroom.loc[1, "label"] = "sport" if newsroom.loc[1, "label"] != "sport" else "arts"
    report = parity(newsroom, corpus, wide)
    assert (report["same"], report["different_count"], report["only_corpus_count"]) == (1, 1, 0)
    assert parity(newsroom, corpus)["newsroom"] == 0
