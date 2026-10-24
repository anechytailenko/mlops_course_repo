"""The keyword baseline (design 5.4 "Baseline"; plan 7.2): a hand-written rule, the bar the trained
model has to clear.

Each class has a list of words and phrases (configs/keyword_lexicon.yaml). KeywordClassifier counts, in the
model's text input (feature "text" of article_features: headline + standfirst + body[:300]), the
whole-word, case-insensitive matches of each class; the probabilities are the shares of the matches.
A text without any match gets the class prior of the training set, so its answer is the most
frequent class; a tie goes to the class with the higher prior. fit only learns that prior: the
rule itself is not fitted, so the baseline needs nothing but the labels.

Strategy: it has the interface of the trained classifier (fit, predict, predict_proba, classes).
"""

import re
from collections.abc import Mapping, Sequence
from pathlib import Path

import numpy as np
import pandas as pd
import yaml

KEYWORDS_PATH = Path(__file__).resolve().parents[3] / "configs" / "keyword_lexicon.yaml"
TEXT_COLUMN = "text"


def load_keywords(path: Path = KEYWORDS_PATH) -> dict[str, list[str]]:
    """Returns the keyword lists of configs/keyword_lexicon.yaml by class."""
    return {c: [str(w) for w in words] for c, words in yaml.safe_load(path.read_text())["keywords"].items()}


class KeywordClassifier:
    """Rule-based classifier over the text feature: the class with the most keyword matches."""

    def __init__(self, keywords: Mapping[str, Sequence[str]], classes: Sequence[str]) -> None:
        """Takes the keywords by class and the classes in output order; every class needs keywords."""
        missing = [c for c in classes if not keywords.get(c)]
        if missing:
            raise ValueError(f"no keywords for classes {missing}")
        self.classes = list(classes)
        self.patterns = [re.compile(r"\b(?:" + "|".join(re.escape(w.lower()) for w in keywords[c]) + r")\b") for c in classes]
        self.prior = np.full(len(classes), 1 / len(classes))

    def fit(self, features: pd.DataFrame, labels: Sequence[str]) -> "KeywordClassifier":
        """Learns the class prior from the training labels (the answer when nothing matches)."""
        counts = pd.Series(list(labels)).value_counts()
        prior = np.array([counts.get(c, 0) for c in self.classes], dtype=float)
        if prior.sum() == 0:
            raise ValueError("no training labels among the classes")
        self.prior = prior / prior.sum()
        return self

    def matches(self, texts: Sequence[str]) -> np.ndarray:
        """Returns a texts × classes matrix of keyword match counts."""
        lowered = [str(t).lower() for t in texts]
        return np.array([[len(p.findall(t)) for p in self.patterns] for t in lowered], dtype=float)

    def predict_proba(self, features: pd.DataFrame) -> np.ndarray:
        """Returns the share of each class among the matches, or the prior for a text without any."""
        counts = self.matches(features[TEXT_COLUMN])
        totals = counts.sum(axis=1, keepdims=True)
        return np.where(totals > 0, counts / np.maximum(totals, 1), self.prior)

    def predict(self, features: pd.DataFrame) -> np.ndarray:
        """Returns the class with the highest probability; a tie goes to the higher prior."""
        scores = self.predict_proba(features) + self.prior * 1e-9
        return np.array(self.classes)[scores.argmax(axis=1)]
