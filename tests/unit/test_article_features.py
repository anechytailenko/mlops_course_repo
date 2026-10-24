"""Unit tests of news.features.article_features: one function for the training row and the request
(design 5.3 "Training/serving skew guard"; plan 6.4)."""

import math
from datetime import UTC, datetime

import pandas as pd
import pytest

from news.features.article_features import (
    ArticleInput,
    AuthorDefaults,
    article_features,
    feature_names,
    features_frame,
)
from news.features.author_stats import share_column
from news.sections import SectionMap

CLASSES = SectionMap.load().classes
ASKED = datetime(2026, 11, 27, 10, 6, tzinfo=UTC)
AUTHOR_ROW = {"author_articles_30d": 4, **{share_column(c): 0.0 for c in CLASSES},
              share_column("business"): 0.75, share_column("politics"): 0.25}
DEFAULTS = AuthorDefaults.from_labels(["sport", "sport", "business", "arts"], CLASSES)


def training_row(**changes: object) -> dict:
    """A row of training_dataset for toy example A: entity_df columns plus the joined author features."""
    row = {"article_id": "business/2026/nov/27/burnham-funding-gap", "version_id": 105, "author_id": "profile/richard-partington",
           "event_timestamp": pd.Timestamp(ASKED), "headline": "Burnham", "standfirst": "Funding gap",
           "body": "Andy Burnham said " * 40, "text_hash": "a2", "label": "politics", "published_at": pd.Timestamp(ASKED),
           "final_at": pd.Timestamp(ASKED), "in_holdout": False, "feature_version": "v2", **AUTHOR_ROW}
    return row | changes


def request() -> dict:
    """The POST /v1/classify body of the same draft, asked at the same moment."""
    row = training_row()
    return {"article_id": row["article_id"], "headline": row["headline"], "standfirst": row["standfirst"], "body": row["body"],
            "author_id": row["author_id"], "requested_at": "2026-11-27T10:06:00Z"}


def test_the_training_row_and_the_request_of_one_article_give_the_same_features() -> None:
    """Training (Feast offline row) and serving (request + the same online values) agree exactly."""
    trained = article_features(ArticleInput.from_example(training_row()), training_row(), DEFAULTS)
    served = article_features(ArticleInput.from_request(request()), dict(AUTHOR_ROW), DEFAULTS)
    assert trained == served
    assert list(trained) == feature_names(CLASSES)


def test_ids_and_the_label_are_never_features() -> None:
    """Another article id, author id, label or version changes nothing; none is a feature name."""
    base = article_features(ArticleInput.from_example(training_row()), training_row(), DEFAULTS)
    other = training_row(article_id="other/1", author_id="profile/x", label="sport", version_id=1, text_hash="zz")
    assert article_features(ArticleInput.from_example(other), other, DEFAULTS) == base
    assert not {"article_id", "author_id", "label", "version_id", "text_hash"} & set(base)


def test_the_article_features() -> None:
    """text cuts body at 300 characters; log1p of 120 words; Friday 10:00 UTC."""
    got = article_features(ArticleInput.from_example(training_row()), training_row(), DEFAULTS)
    assert got["text"] == "Burnham Funding gap " + ("Andy Burnham said " * 40)[:300]
    assert got["log_wordcount"] == pytest.approx(math.log1p(120))
    assert (got["request_hour"], got["request_weekday"]) == (10, 4)
    assert got["author_articles_30d"] == 4 and got[share_column("business")] == 0.75


@pytest.mark.parametrize("author", [None, {}, {**AUTHOR_ROW, "author_articles_30d": float("nan")}])
def test_an_author_without_a_row_gets_0_and_the_prior(author: dict | None) -> None:
    """No row (staff, new author, Feast NaN) gives 0 articles and the training prior."""
    got = article_features(ArticleInput.from_request(request()), author, DEFAULTS)
    assert got["author_articles_30d"] == 0
    assert got[share_column("sport")] == 0.5 and got[share_column("business")] == 0.25
    assert got[share_column("politics")] == 0.0


def test_the_prior_is_fitted_on_the_labels_in_class_order() -> None:
    """Shares in the order of the section map, summing to 1; no labels is an error."""
    assert DEFAULTS.classes == list(CLASSES) and sum(DEFAULTS.priors.values()) == pytest.approx(1)
    with pytest.raises(ValueError):
        AuthorDefaults.from_labels([], CLASSES)


def test_features_frame_keeps_the_rows_of_training_dataset() -> None:
    """One feature row per training row, in order; the empty author of the second row is defaulted."""
    dataset = pd.DataFrame([training_row(), training_row(author_articles_30d=float("nan"))])
    frame = features_frame(dataset, DEFAULTS)
    assert list(frame.columns) == feature_names(CLASSES) and len(frame) == 2
    assert list(frame.author_articles_30d) == [4, 0]
