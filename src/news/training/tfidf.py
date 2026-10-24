"""The trained section classifier (design 5.4 "Model"; plan 7.3): TF-IDF over the text feature plus
the scaled numeric features of article_features(), into a multinomial logistic regression.

The input is the frame of news.features.article_features (feature_names): "text" goes to a TF-IDF
vectoriser (words and word pairs, sublinear term frequency, terms in at least 2 training texts),
the other 13 columns (log_wordcount, request hour and weekday, the author's article count and 9
class shares) to a StandardScaler. Both are fitted on the training window only. class_weight is
the one hyperparameter chosen on the validation window (by macro-F1, tune); C stays at 1.

Strategy: the same interface as the keyword baseline (fit, predict, predict_proba, classes), with
probabilities in the order of the section map's classes.
"""

from collections.abc import Sequence
from dataclasses import dataclass

import numpy as np
import pandas as pd
from sklearn.compose import ColumnTransformer
from sklearn.feature_extraction.text import TfidfVectorizer
from sklearn.linear_model import LogisticRegression
from sklearn.metrics import f1_score
from sklearn.pipeline import Pipeline
from sklearn.preprocessing import StandardScaler

from news.features.article_features import feature_names

CLASS_WEIGHTS = (None, "balanced")


class TfidfLogRegClassifier:
    """TF-IDF + scaled numeric features -> logistic regression, as one scikit-learn pipeline."""

    def __init__(self, classes: Sequence[str], class_weight: str | None = None, c: float = 1.0,
                 max_features: int = 50_000, seed: int = 0) -> None:
        """Takes the classes in output order and the hyperparameters; nothing is fitted yet."""
        self.classes = list(classes)
        self.params = {"class_weight": class_weight, "C": c, "max_features": max_features, "seed": seed}
        numeric = feature_names(classes)[1:]
        self.pipeline = Pipeline([
            ("features", ColumnTransformer([
                ("text", TfidfVectorizer(ngram_range=(1, 2), min_df=2, sublinear_tf=True, max_features=max_features), "text"),
                ("numeric", StandardScaler(), numeric),
            ])),
            ("model", LogisticRegression(C=c, class_weight=class_weight, max_iter=2000, random_state=seed)),
        ])

    def fit(self, features: pd.DataFrame, labels: Sequence[str]) -> "TfidfLogRegClassifier":
        """Fits vectoriser, scaler and model on the training window."""
        self.pipeline.fit(features, list(labels))
        return self

    def predict_proba(self, features: pd.DataFrame) -> np.ndarray:
        """Returns probabilities in the order of classes; a class absent from training gets 0."""
        raw = self.pipeline.predict_proba(features)
        fitted = list(self.pipeline.classes_)
        proba = np.zeros((len(features), len(self.classes)))
        for i, c in enumerate(self.classes):
            if c in fitted:
                proba[:, i] = raw[:, fitted.index(c)]
        return proba

    def predict(self, features: pd.DataFrame) -> np.ndarray:
        """Returns the most probable class of each row."""
        return np.array(self.classes)[self.predict_proba(features).argmax(axis=1)]


@dataclass(frozen=True)
class Tuning:
    """The chosen class_weight, its fitted classifier and the validation macro-F1 of every candidate."""

    best: TfidfLogRegClassifier
    class_weight: str | None
    scores: dict[str, float]


def tune(classes: Sequence[str], train: pd.DataFrame, train_labels: Sequence[str], validation: pd.DataFrame,
         validation_labels: Sequence[str], weights: Sequence[str | None] = CLASS_WEIGHTS, seed: int = 0) -> Tuning:
    """Fits one classifier per class_weight on train and keeps the best macro-F1 on validation (the
    first candidate wins a tie)."""
    scores, best, chosen = {}, None, None
    for weight in weights:
        model = TfidfLogRegClassifier(classes, class_weight=weight, seed=seed).fit(train, train_labels)
        score = float(f1_score(list(validation_labels), model.predict(validation), labels=list(classes),
                               average="macro", zero_division=0))
        scores[str(weight)] = score
        if best is None or score > scores[str(chosen)]:
            best, chosen = model, weight
    return Tuning(best, chosen, scores)
