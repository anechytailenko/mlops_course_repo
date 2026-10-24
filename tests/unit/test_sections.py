"""Unit tests for news.sections: the committed section map is consistent and equals the Go migration."""

import re
from pathlib import Path

import pytest

from news.sections import Fate, SectionMap, SectionMapError

REPO = Path(__file__).resolve().parents[2]
MIGRATION = REPO / "services" / "article-service" / "migrations" / "00001_newsroom_schema.sql"


def committed() -> SectionMap:
    """Loads configs/section_map.yaml from the repository."""
    return SectionMap.load(REPO / "configs" / "section_map.yaml")


def migration_sections() -> list[str]:
    """Returns the section ids that migration 00001 inserts, in order."""
    sql = MIGRATION.read_text()
    values = sql[sql.index("INSERT INTO sections") : sql.index(";", sql.index("INSERT INTO sections"))]
    return re.findall(r"\('([a-z-]+)',", values)


def test_classes_equal_the_sections_table() -> None:
    """The nine classes of the map are exactly the rows editors choose from (Python and Go agree)."""
    assert list(committed().classes) == migration_sections()
    assert len(migration_sections()) == 9


def test_topical_sections_get_their_class() -> None:
    """football is sport, film is screen, money is business, science is science-tech."""
    sections = committed()
    labels = {s: sections.label(s) for s in ("football", "film", "money", "science", "education")}
    assert labels == {
        "football": "sport",
        "film": "screen",
        "money": "business",
        "science": "science-tech",
        "education": "society",
    }


def test_opinion_and_regional_desks_are_excluded_not_labelled() -> None:
    """commentisfree and the regional desks have no class; they are excluded on purpose."""
    sections = committed()
    for section in ("commentisfree", "world", "us-news", "uk-news", "australia-news", "news"):
        assert sections.label(section) is None
        assert sections.fate(section) is Fate.EXCLUDED


def test_unknown_sections_are_unmapped_and_counted() -> None:
    """A sponsored section is unknown to the map; the unmapped share feeds the monitoring alert."""
    sections = committed()
    assert sections.fate("volvo-pack-and-go") is Fate.UNMAPPED
    assert sections.unmapped_share(["sport", "world", "volvo-pack-and-go", "film"]) == 0.25
    assert sections.unmapped_share([]) == 0.0


def test_version_and_digest_identify_the_file() -> None:
    """The version comes from the file, the digest from its bytes (12 hex characters)."""
    sections = committed()
    assert sections.version == 1
    assert re.fullmatch(r"[0-9a-f]{12}", sections.digest)


@pytest.mark.parametrize(
    ("data", "message"),
    [
        ({"version": 1, "classes": ["a", "a"], "map": {"x": "a"}}, "unique"),
        ({"version": 1, "classes": ["a"], "map": {"x": "b"}}, "do not exist"),
        ({"version": 1, "classes": ["a"], "map": {"x": "a"}, "exclude": ["x"]}, "both mapped and excluded"),
        ({"version": 1, "classes": ["a", "b"], "map": {"x": "a"}}, "no Guardian section"),
    ],
)
def test_inconsistent_maps_are_refused(data: dict, message: str) -> None:
    """Duplicate classes, unknown classes, double-listed sections and empty classes are errors."""
    with pytest.raises(SectionMapError, match=message):
        SectionMap.parse(data)
