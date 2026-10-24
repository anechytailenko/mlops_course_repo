"""Unit tests of news.training.split: windows of whole UTC days by published_at (design 5.4; plan 7.1)."""

from datetime import UTC, date, datetime

import pandas as pd
import pytest

from news.training.split import TimeSplit


def examples(*published: str) -> pd.DataFrame:
    """Returns examples a0, a1, … published at the given UTC times."""
    return pd.DataFrame({"article_id": [f"a{i}" for i in range(len(published))],
                         "published_at": pd.to_datetime(list(published), utc=True, format="ISO8601")})


def ids(frame: pd.DataFrame) -> list[str]:
    """Returns the article ids of a part."""
    return list(frame.article_id)


def test_model_v1_boundaries_are_midnights() -> None:
    """The last second of 31.08 is train, 00:00 of 1.09 validation, 15.09 23:59 validation, 16.09
    test, 30.09 23:59 test; 1.10 belongs to no part."""
    frame = examples("2026-07-01T00:37Z", "2026-08-31T23:59:59Z", "2026-09-01T00:00Z", "2026-09-15T23:59Z",
                     "2026-09-16T00:00Z", "2026-09-30T23:59Z", "2026-10-01T00:00Z")
    parts = TimeSplit.model_v1().apply(frame)
    assert (ids(parts.train), ids(parts.validation), ids(parts.test)) == (["a0", "a1"], ["a2", "a3"], ["a4", "a5"])


def test_parts_are_disjoint_and_lose_nothing_before_the_end() -> None:
    """Every example before end lies in exactly one part."""
    frame = examples(*pd.date_range("2026-07-01", "2026-09-30 23:00", freq="7h", tz=UTC).astype(str))
    parts = TimeSplit.model_v1().apply(frame)
    together = ids(parts.train) + ids(parts.validation) + ids(parts.test)
    assert sorted(together) == sorted(ids(frame)) and len(set(together)) == len(together)


def test_retraining_windows_end_at_the_day_of_as_of() -> None:
    """as_of 1.12 10:00: test 17.11 → 30.11 (14 days), validation 10.11 → 16.11 (7 days)."""
    split = TimeSplit.for_retraining(datetime(2026, 12, 1, 10, tzinfo=UTC))
    assert (split.validation_start, split.test_start, split.end) == (date(2026, 11, 10), date(2026, 11, 17), date(2026, 12, 1))
    assert split.describe() == {"train": "… → 2026-11-09", "validation": "2026-11-10 → 2026-11-16", "test": "2026-11-17 → 2026-11-30"}


def test_windows_out_of_order_are_rejected() -> None:
    """validation must start before test, test before end."""
    with pytest.raises(ValueError):
        TimeSplit(date(2026, 9, 16), date(2026, 9, 1), date(2026, 10, 1))
