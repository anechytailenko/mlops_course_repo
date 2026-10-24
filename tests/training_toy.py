"""A toy training_dataset for the training tests: 17 days of sport, politics and arts articles with
distinct words, author features missing (plans 7.4, 8.3)."""

from datetime import UTC, date, datetime, timedelta

import numpy as np
import pandas as pd

from news.features.names import share_column
from news.sections import SectionMap
from news.training.split import TimeSplit

CLASSES = SectionMap.load().classes
WORDS = {"sport": "football goal match striker", "arts": "album band concert singer",
         "politics": "minister parliament vote election"}
SPLIT = TimeSplit(date(2026, 9, 21), date(2026, 9, 24), date(2026, 9, 27))
AS_OF = datetime(2026, 9, 28, tzinfo=UTC)


def rows(first: date, days: int, seed: int) -> list[dict]:
    """Returns training_dataset rows: per day 2 sport, 2 politics and 1 arts article, author
    features missing (the defaults apply)."""
    rng = np.random.default_rng(seed)
    out = []
    for d in range(days):
        moment = datetime.combine(first + timedelta(days=d), datetime.min.time(), UTC) + timedelta(hours=9)
        for i, label in enumerate(["sport", "sport", "politics", "politics", "arts"]):
            text = " ".join(rng.choice(WORDS[label].split(), 6))
            out.append({"article_id": f"{label}/{d}/{i}", "author_id": "profile/x", "headline": text, "standfirst": "",
                        "body": text + " and more words", "label": label, "event_timestamp": moment,
                        "published_at": moment, "author_articles_30d": float("nan"),
                        **{share_column(c): float("nan") for c in CLASSES}})
    return out


class FakeDataset:
    """training_dataset over fixed rows: records each as_of it is built for."""

    def __init__(self, frame: pd.DataFrame) -> None:
        """Takes the rows build returns."""
        self.frame, self.built = frame, []

    def loaded_until(self) -> datetime:
        """Returns the fixed end of loading."""
        return AS_OF

    def build(self, as_of: datetime) -> pd.DataFrame:
        """Returns the rows and records as_of."""
        self.built.append(as_of)
        return self.frame


def dataset() -> FakeDataset:
    """10 days of train (11.09-20.09), 3 of validation, 3 of test, 1 after the end."""
    return FakeDataset(pd.DataFrame(rows(date(2026, 9, 11), 17, seed=1)))
