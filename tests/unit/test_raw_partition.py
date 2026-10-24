"""The raw corpus format as Python reads it (design 5.2): the golden partition
tests/fixtures/guardian/partition was written by the Go writer of newsroom-simulator
(TestGoldenPartitionIsWhatTheWriterProduces keeps it current). Training reads the same layout:
date=D/page-N.json as the API returned them and _manifest.json describing them."""

import hashlib
import json
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
PARTITION = REPO / "tests" / "fixtures" / "guardian" / "partition" / "date=2026-10-23"
MANIFEST_KEYS = {"articles", "day", "fetched_at", "files", "pages", "published_on_day", "query", "total", "writer_version"}


def manifest() -> dict:
    """Returns the manifest of the golden partition."""
    return json.loads((PARTITION / "_manifest.json").read_text())


def test_manifest_has_format_1() -> None:
    """The manifest has exactly the keys of format 1 and is sorted JSON with a two-space indent, as
    json.dumps(indent=2, sort_keys=True) writes it."""
    text = (PARTITION / "_manifest.json").read_text()
    data = json.loads(text)
    assert set(data) == MANIFEST_KEYS
    assert data["writer_version"] == 1
    assert json.dumps(data, indent=2, sort_keys=True) == text


def test_files_match_their_checksums_and_counts() -> None:
    """Every page file listed has the sha256 and the article count the manifest records."""
    data = manifest()
    assert sorted(p.name for p in PARTITION.glob("page-*.json")) == sorted(data["files"])
    for name, entry in data["files"].items():
        raw = (PARTITION / name).read_bytes()
        assert hashlib.sha256(raw).hexdigest() == entry["sha256"]
        assert len(json.loads(raw)["response"]["results"]) == entry["articles"]
    assert sum(e["articles"] for e in data["files"].values()) == data["articles"]


def test_query_is_one_last_modified_day() -> None:
    """The partition holds the articles last modified on its day, oldest first, 200 per page."""
    data = manifest()
    assert data["day"] == "2026-10-23"
    assert data["query"]["from-date"] == data["query"]["to-date"] == data["day"]
    assert (data["query"]["use-date"], data["query"]["order-by"], data["query"]["page-size"]) == ("last-modified", "oldest", "200")
