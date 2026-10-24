"""Unit tests of news.training.tfidf and news.training.classifiers (design 5.4; plan 7.3)."""

import numpy as np
import pandas as pd
import pytest

from news.features.article_features import feature_names
from news.sections import SectionMap
from news.training.classifiers import make_classifier
from news.training.keywords import KeywordClassifier
from news.training.tfidf import TfidfLogRegClassifier, tune

CLASSES = SectionMap.load().classes
WORDS = {"sport": "football goal match striker", "arts": "album band concert singer",
         "politics": "minister parliament vote election"}


def frame(labels: list[str], seed: int = 0) -> pd.DataFrame:
    """Returns a features frame for labels: the text draws 4 of the class words, the numeric columns
    are 0 (these tests are about the text)."""
    rng = np.random.default_rng(seed)
    rows = []
    for label in labels:
        words = WORDS[label].split()
        text = " ".join(rng.choice(words, 4)) + " some common words"
        rows.append({"text": text, **dict.fromkeys(feature_names(CLASSES)[1:], 0.0)})
    return pd.DataFrame(rows, columns=feature_names(CLASSES))


LABELS = (["sport"] * 12 + ["arts"] * 8 + ["politics"] * 6) * 4


def test_predicts_the_classes_of_the_text() -> None:
    """Trained on three classes, it predicts them back on new texts of the same classes."""
    model = TfidfLogRegClassifier(CLASSES).fit(frame(LABELS), LABELS)
    test = ["sport", "arts", "politics"] * 3
    assert (model.predict(frame(test, seed=1)) == np.array(test)).mean() >= 0.9


def test_probabilities_follow_the_section_map_and_absent_classes_get_zero() -> None:
    """9 columns in class order summing to 1; screen was never trained, so its column is 0."""
    proba = TfidfLogRegClassifier(CLASSES).fit(frame(LABELS), LABELS).predict_proba(frame(["arts"], seed=2))
    assert proba.shape == (1, 9) and np.isclose(proba.sum(), 1)
    assert proba[0, CLASSES.index("screen")] == 0 and proba[0].argmax() == CLASSES.index("arts")


def test_the_same_data_and_seed_give_the_same_model() -> None:
    """Two fits give identical probabilities (reproducibility, design 5.4)."""
    one = TfidfLogRegClassifier(CLASSES, seed=7).fit(frame(LABELS), LABELS).predict_proba(frame(LABELS, seed=3))
    two = TfidfLogRegClassifier(CLASSES, seed=7).fit(frame(LABELS), LABELS).predict_proba(frame(LABELS, seed=3))
    assert np.array_equal(one, two)


def test_tune_scores_every_class_weight_and_keeps_the_best() -> None:
    """Both candidates are scored on validation; the kept model has the highest macro-F1."""
    validation = ["sport", "arts", "politics"] * 2
    result = tune(CLASSES, frame(LABELS), LABELS, frame(validation, seed=4), validation)
    assert set(result.scores) == {"None", "balanced"}
    assert result.scores[str(result.class_weight)] == max(result.scores.values())
    assert result.best.params["class_weight"] == result.class_weight


def test_the_factory_builds_both_strategies_by_name() -> None:
    """keyword and tfidf share the interface; an unknown name is an error."""
    keyword, tfidf = make_classifier("keyword", CLASSES), make_classifier("tfidf", CLASSES, class_weight="balanced")
    assert isinstance(keyword, KeywordClassifier) and tfidf.params["class_weight"] == "balanced"
    for model in (keyword, tfidf):
        assert all(callable(getattr(model, m)) for m in ("fit", "predict", "predict_proba")) and model.classes == list(CLASSES)
    with pytest.raises(ValueError):
        make_classifier("bert", CLASSES)
