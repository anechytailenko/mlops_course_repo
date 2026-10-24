"""Unit tests of news.training.snapshot without dvc: the same rows give the same bytes, the md5 of a
pointer, and SnapshotDataset (plan 8.2)."""

from datetime import UTC, datetime
from pathlib import Path

import pandas as pd
import pyarrow.parquet as pq
import pytest

from news.training.snapshot import (
    SnapshotDataset,
    TrainingSnapshot,
    file_md5,
    pointer_md5,
    write_parquet,
)

AS_OF = datetime(2026, 10, 1, tzinfo=UTC)


def frame() -> pd.DataFrame:
    """Returns two training_dataset-like rows: a time, text, a label and a missing author feature."""
    return pd.DataFrame({
        "article_id": ["sport/1", "arts/2"],
        "event_timestamp": pd.to_datetime(["2026-09-01T09:00Z", "2026-09-02T10:30Z"]),
        "headline": ["Goal", "Album"], "label": ["sport", "arts"],
        "author_articles_30d": [4.0, float("nan")],
    }, index=[7, 3])


def test_the_same_rows_give_the_same_bytes(tmp_path: Path) -> None:
    """Two writes of equal rows (even with another pandas index) have one md5."""
    write_parquet(frame(), tmp_path / "a.parquet")
    write_parquet(frame().reset_index(drop=True), tmp_path / "b.parquet")
    assert file_md5(tmp_path / "a.parquet") == file_md5(tmp_path / "b.parquet")


def test_the_file_has_no_index_and_no_library_metadata(tmp_path: Path) -> None:
    """Only the data columns; no pandas metadata (it would carry the pandas version)."""
    write_parquet(frame(), tmp_path / "a.parquet")
    schema = pq.read_schema(tmp_path / "a.parquet")
    assert schema.names == list(frame().columns) and not schema.metadata
    back = pd.read_parquet(tmp_path / "a.parquet")
    pd.testing.assert_frame_equal(back, frame().reset_index(drop=True), check_dtype=False)
    assert str(back.event_timestamp.dt.tz) == "UTC"


def test_the_data_version_is_the_md5_of_the_pointer(tmp_path: Path) -> None:
    """pointer_md5 reads outs[0].md5 of a single-file .dvc."""
    pointer = tmp_path / "x.parquet.dvc"
    pointer.write_text("outs:\n- md5: 0123abcd\n  size: 10\n  hash: md5\n  path: x.parquet\n")
    assert pointer_md5(pointer) == "0123abcd"


def test_the_file_of_an_as_of_is_named_by_its_utc_hour() -> None:
    """as_of 2026-10-01 00:00 UTC -> data/training/as_of=2026-10-01T00.parquet."""
    assert TrainingSnapshot(dvc=None).relative_path(AS_OF) == Path("data/training/as_of=2026-10-01T00.parquet")


def test_snapshot_dataset_answers_only_for_its_as_of() -> None:
    """build(as_of) returns the rows; another as_of is refused; loaded_until is the as_of."""
    dataset = SnapshotDataset(frame(), AS_OF)
    assert dataset.loaded_until() == AS_OF and len(dataset.build(AS_OF)) == 2
    with pytest.raises(ValueError):
        dataset.build(datetime(2026, 11, 1, tzinfo=UTC))


def test_the_pointer_name_gives_the_as_of() -> None:
    """as_of=2026-10-01T00.parquet.dvc is as_of 2026-10-01 00:00 UTC; any other name is refused."""
    assert TrainingSnapshot.as_of(Path("x/as_of=2026-10-01T00.parquet.dvc")) == datetime(2026, 10, 1, tzinfo=UTC)
    with pytest.raises(ValueError, match="not a snapshot pointer"):
        TrainingSnapshot.as_of(Path("training.parquet.dvc"))
