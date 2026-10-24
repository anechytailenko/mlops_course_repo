"""article_features(): the one function that turns an example into model input, for training and for
serving (design 5.3 "Features and their serving-time source", "Training/serving skew guard"; plan 6.4).

An article reaches the model in two shapes: a row of training_dataset (entity_df columns plus the
author features Feast joined point in time) and a POST /v1/classify body ({article_id, headline,
standfirst, body, author_id, requested_at} plus the author features read from the online store).
ArticleInput takes either one into the same fields; the moment the model is asked is event_timestamp
of the example and requested_at of the request, which are the same moment (suggested_at).
article_features computes from it:

* text: headline + standfirst + the first 300 characters of body (the TF-IDF input; the vectoriser
  itself is fitted by training);
* log_wordcount: log1p of the number of words in body;
* request_hour, request_weekday: UTC hour and weekday (Monday = 0) of the request;
* author_articles_30d and author_class_share_30d_<class> ×9 from the author_stats row, or for an
  author without one (staff, a new author, a row older than the TTL) 0 and the class prior of the
  training set (AuthorDefaults, fitted with the model and stored with it).

article_id, author_id, the label and every other field never become features.
"""

import math
from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime

import pandas as pd

from news.features.names import COUNT_FEATURE, share_column

BODY_CHARS = 300


@dataclass(frozen=True)
class ArticleInput:
    """The fields of an article the features are computed from, whatever shape it came in."""

    headline: str
    standfirst: str
    body: str
    requested_at: datetime

    @classmethod
    def from_example(cls, row: Mapping) -> "ArticleInput":
        """Takes a row of entity_df or training_dataset: the model was asked at event_timestamp."""
        return cls(row["headline"] or "", row["standfirst"] or "", row["body"] or "", _utc(row["event_timestamp"]))

    @classmethod
    def from_request(cls, body: Mapping) -> "ArticleInput":
        """Takes a POST /v1/classify body; requested_at is an ISO time or a datetime."""
        return cls(body.get("headline") or "", body.get("standfirst") or "", body.get("body") or "",
                   _utc(body["requested_at"]))


@dataclass(frozen=True)
class AuthorDefaults:
    """The author features of an author without an author_stats row: no articles and the class prior,
    the share of each class among the training labels."""

    priors: Mapping[str, float]

    @classmethod
    def from_labels(cls, labels: Iterable[str], classes: Sequence[str]) -> "AuthorDefaults":
        """Fits the prior on the training labels, in the order of classes; a class without labels gets 0."""
        counts = pd.Series(list(labels)).value_counts()
        total = int(counts.sum())
        if total == 0:
            raise ValueError("no training labels to fit the class prior on")
        return cls({c: int(counts.get(c, 0)) / total for c in classes})

    @property
    def classes(self) -> list[str]:
        """Returns the classes in feature order."""
        return list(self.priors)


def feature_names(classes: Sequence[str]) -> list[str]:
    """Returns the names article_features produces, in order."""
    return ["text", "log_wordcount", "request_hour", "request_weekday", COUNT_FEATURE, *(share_column(c) for c in classes)]


def article_features(article: ArticleInput, author: Mapping | None, defaults: AuthorDefaults) -> dict:
    """Takes the article, its author_stats values (None or missing values: no row) and the defaults;
    returns the model input as a dict in the order of feature_names."""
    known = author is not None and not _missing(author.get(COUNT_FEATURE))
    features = {
        "text": " ".join([article.headline, article.standfirst, article.body[:BODY_CHARS]]),
        "log_wordcount": math.log1p(len(article.body.split())),
        "request_hour": article.requested_at.hour,
        "request_weekday": article.requested_at.weekday(),
        COUNT_FEATURE: int(author[COUNT_FEATURE]) if known else 0,
    }
    for c in defaults.classes:
        features[share_column(c)] = float(author[share_column(c)]) if known else defaults.priors[c]
    return features


def features_frame(training_dataset: pd.DataFrame, defaults: AuthorDefaults) -> pd.DataFrame:
    """Returns the model input of every training_dataset row (same order), through article_features."""
    rows = training_dataset.to_dict("records")
    names = feature_names(defaults.classes)
    return pd.DataFrame([article_features(ArticleInput.from_example(r), r, defaults) for r in rows], columns=names)


def _missing(value: object) -> bool:
    """Returns whether a feature value is absent (None, NaN or pandas NA)."""
    return value is None or bool(pd.isna(value))


def _utc(value: object) -> datetime:
    """Returns a time in UTC from a datetime, a pandas Timestamp or an ISO string; naive is UTC."""
    moment = pd.Timestamp(value).to_pydatetime()
    return moment.replace(tzinfo=UTC) if moment.tzinfo is None else moment.astimezone(UTC)
