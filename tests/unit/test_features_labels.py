"""Unit tests of news.features.labels: one final label per article (design F4, plan 5L) on the toy
example of section 21.7."""

from pathlib import Path

from toy_newsroom import A, B, at, earlier, load, story, version

from news.clean import CleanArticlesTable, CleanCatalog
from news.features.labels import LABELS_SQL


def labels(tmp_path: Path, rows: list[dict]) -> dict[str, dict]:
    """Loads rows into a local clean.articles and returns the labels by article id."""
    table = CleanArticlesTable(str(tmp_path / "clean"))
    load(table, rows)
    return {r["article_id"]: r for r in CleanCatalog(table).rows(LABELS_SQL)}


def test_one_label_per_article_from_the_last_version_before_final_at(tmp_path: Path) -> None:
    """Nine versions of A and B give two labels: A's typo fix of 28.11 09:30 (21 h 43 min after
    publication) is its last version before final_at, so A is politics with the fixed text; B's
    section-only correction at 10:15 makes it screen. The first sections (business, arts) are gone."""
    found = labels(tmp_path, story())
    assert {a: (r["version_id"], r["label"]) for a, r in found.items()} == {A: (105, "politics"), B: (204, "screen")}
    assert found[A]["body"] == "a2 fixed" and found[A]["final_at"] == at(28, 11, 47)
    assert found[B]["final_at"] == at(28, 15, 30)


def test_event_timestamp_is_the_suggestion_and_published_at_without_one(tmp_path: Path) -> None:
    """The example is at the moment the model was asked; an article with no suggestion at its
    publication."""
    found = labels(tmp_path, [*story(), *earlier()])
    assert found[A]["event_timestamp"] == at(27, 10, 6) and found[B]["event_timestamp"] == at(27, 14, 1)
    plain = version("x/2026/nov/20/plain", 70, "U", at(20, 9), "published", "sport", published_at=at(20, 9))
    assert labels(tmp_path / "p", [plain])[plain["article_id"]]["event_timestamp"] == at(20, 9)


def test_changes_after_final_at_do_not_move_the_label(tmp_path: Path) -> None:
    """A version committed after final_at (a later text edit, or a section change that article-service
    would refuse) is not the label."""
    late = version(A, 106, "U", at(29, 9), "published", "sport", at(27, 11, 47), "business", at(27, 10, 6), body="later")
    found = labels(tmp_path, [*story(), late])
    assert (found[A]["version_id"], found[A]["label"], found[A]["body"]) == (105, "politics", "a2 fixed")


def test_snapshot_rows_are_labels_and_an_early_delete_leaves_none(tmp_path: Path) -> None:
    """An article published before the slot is one S version committed after its final_at and still
    has a label; an article deleted before its final_at has none; one deleted later keeps it."""
    early = [version("new/1", 60, "U", at(21, 10), "published", "sport", at(21, 10)),
             version("new/1", 61, "D", at(21, 12), "published", "sport", at(21, 10))]
    later = [version("new/2", 62, "U", at(21, 10), "published", "sport", at(21, 10)),
             version("new/2", 63, "D", at(23, 10), "published", "sport", at(21, 10))]
    found = labels(tmp_path, [*earlier(), *early, *later])
    assert sorted(found) == ["new/2", "old/1", "old/2", "old/3", "old/4"]
    assert found["old/1"]["final_at"] == at(12, 9) and found["new/2"]["version_id"] == 62
