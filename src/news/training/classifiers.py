"""Factory of the section classifiers by name (design 5.4; plan 7.3): "keyword" is the rule-based
baseline, "tfidf" the trained model. Both implement fit, predict, predict_proba and classes
(Strategy), so training, evaluation and serving do not care which one they hold."""

from collections.abc import Sequence

from news.training.keywords import KeywordClassifier, load_keywords
from news.training.tfidf import TfidfLogRegClassifier

CLASSIFIERS = ("keyword", "tfidf")


def make_classifier(name: str, classes: Sequence[str], **params: object) -> KeywordClassifier | TfidfLogRegClassifier:
    """Returns an unfitted classifier by name; params go to the trained model's constructor."""
    if name == "keyword":
        return KeywordClassifier(load_keywords(), classes)
    if name == "tfidf":
        return TfidfLogRegClassifier(classes, **params)
    raise ValueError(f"unknown classifier {name!r}; choose one of {CLASSIFIERS}")
