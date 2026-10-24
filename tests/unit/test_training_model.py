"""Unit tests of news.training.model: the pyfunc answers a /v1/classify request exactly as the
fitted classifier answers the training row of the same article (plan 8.3, design 5.3 skew guard)."""

import numpy as np
import pandas as pd
import pytest
from training_toy import CLASSES, SPLIT, dataset

from news.features.article_features import AuthorDefaults, features_frame
from news.features.names import COUNT_FEATURE, share_column
from news.training.model import (
    SectionClassifierModel,
    request_columns,
    requests_from_examples,
)
from news.training.tfidf import TfidfLogRegClassifier


@pytest.fixture(scope="module")
def fitted() -> tuple[SectionClassifierModel, pd.DataFrame]:
    """A TF-IDF model fitted on the toy train window, wrapped, and the toy test rows."""
    parts = SPLIT.apply(dataset().frame)
    defaults = AuthorDefaults.from_labels(parts.train.label, CLASSES)
    classifier = TfidfLogRegClassifier(CLASSES).fit(features_frame(parts.train, defaults), list(parts.train.label))
    return SectionClassifierModel(classifier, defaults), parts.test


def test_a_request_gets_the_probabilities_of_its_training_row(fitted: tuple) -> None:
    """requests_from_examples + article_features inside the model = features_frame in training."""
    model, test = fitted
    requests = requests_from_examples(test, CLASSES)
    assert list(requests.columns) == request_columns(CLASSES)
    expected = model.classifier.predict_proba(features_frame(test, model.defaults))
    np.testing.assert_allclose(model.predict_proba(requests), expected)


def test_the_answer_has_top_section_scores_and_top3(fitted: tuple) -> None:
    """top_section is the most probable class, the scores of every class sum to 1, top3 starts with it."""
    model, test = fitted
    answer = model.predict(None, requests_from_examples(test, CLASSES))
    assert list(answer.columns) == ["top_section", "scores", "top3"] and len(answer) == len(test)
    for _, row in answer.iterrows():
        assert set(row.scores) == set(CLASSES) and sum(row.scores.values()) == pytest.approx(1)
        assert row.top_section == max(row.scores, key=row.scores.get) == row.top3[0] and len(row.top3) == 3


def test_an_author_with_features_is_not_given_the_defaults(fitted: tuple) -> None:
    """Author features in the request reach the model; empty ones become the training prior."""
    model, test = fitted
    requests = requests_from_examples(test.head(2), CLASSES)
    requests.loc[0, COUNT_FEATURE] = 12.0
    requests.loc[0, [share_column(c) for c in CLASSES]] = 0.0
    requests.loc[0, share_column("arts")] = 1.0
    features = model.features(requests)
    assert features.loc[0, COUNT_FEATURE] == 12 and features.loc[0, share_column("arts")] == 1.0
    assert features.loc[1, COUNT_FEATURE] == 0
    assert features.loc[1, share_column("sport")] == pytest.approx(model.defaults.priors["sport"])
