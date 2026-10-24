"""The time split of training_dataset (design 5.4 "Split strategy: time-based, never random"; plan 7.1).

Examples are split by published_at into three windows of whole UTC days, never at random and never
by a share of rows (decided 2026-12-01): a window of fixed days compares models on the same span of
news at every retraining, holds every weekday and does not move when one more article arrives.

* Model v1 (as_of 2026-10-01): train before 2026-09-01, validation 2026-09-01 → 09-15, test
  2026-09-16 → 09-30.
* A retraining run at any other as_of: test = the last 14 days before the day of as_of (the
  comparison window, never trained on), validation = the 7 days before them, train = everything
  earlier. for_as_of picks one of the two.

One article is one example (plan 5L), so an article never falls on both sides of a boundary.
"""

from dataclasses import dataclass
from datetime import UTC, date, datetime, time, timedelta

import pandas as pd

TEST_DAYS = 14
VALIDATION_DAYS = 7
V1_AS_OF = datetime(2026, 10, 1, tzinfo=UTC)


@dataclass(frozen=True)
class SplitParts:
    """The three parts of one split, each a DataFrame with the columns of the input."""

    train: pd.DataFrame
    validation: pd.DataFrame
    test: pd.DataFrame

    def sizes(self) -> dict[str, int]:
        """Returns the number of examples per part."""
        return {"train": len(self.train), "validation": len(self.validation), "test": len(self.test)}


@dataclass(frozen=True)
class TimeSplit:
    """Windows by day of published_at: train [.., validation_start), validation [validation_start,
    test_start), test [test_start, end)."""

    validation_start: date
    test_start: date
    end: date

    def __post_init__(self) -> None:
        """Rejects windows out of order or empty."""
        if not self.validation_start < self.test_start < self.end:
            raise ValueError(f"windows out of order: {self}")

    @classmethod
    def model_v1(cls) -> "TimeSplit":
        """The split of model v1 (design 5.4)."""
        return cls(date(2026, 9, 1), date(2026, 9, 16), date(2026, 10, 1))

    @classmethod
    def for_retraining(cls, as_of: datetime, test_days: int = TEST_DAYS, validation_days: int = VALIDATION_DAYS) -> "TimeSplit":
        """The split of a retraining run at as_of: the windows end at 00:00 UTC of the day of as_of."""
        end = as_of.astimezone(UTC).date()
        test_start = end - timedelta(days=test_days)
        return cls(test_start - timedelta(days=validation_days), test_start, end)

    @classmethod
    def for_as_of(cls, as_of: datetime) -> "TimeSplit":
        """The split of a run at as_of: model_v1 for the as_of of model v1, otherwise for_retraining."""
        return cls.model_v1() if as_of == V1_AS_OF else cls.for_retraining(as_of)

    def apply(self, frame: pd.DataFrame) -> SplitParts:
        """Splits frame by published_at; rows published at or after end belong to no part."""
        published = pd.to_datetime(frame["published_at"], utc=True)
        validation, test, end = (_midnight(d) for d in (self.validation_start, self.test_start, self.end))
        return SplitParts(
            train=frame[published < validation],
            validation=frame[(published >= validation) & (published < test)],
            test=frame[(published >= test) & (published < end)],
        )

    def describe(self) -> dict[str, str]:
        """Returns the windows as text for the run log (inclusive last days)."""
        last = timedelta(days=1)
        return {"train": f"… → {self.validation_start - last}",
                "validation": f"{self.validation_start} → {self.test_start - last}",
                "test": f"{self.test_start} → {self.end - last}"}


def _midnight(day: date) -> pd.Timestamp:
    """Returns 00:00 UTC of day."""
    return pd.Timestamp(datetime.combine(day, time(), UTC))
