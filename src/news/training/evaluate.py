"""Offline evaluation of a section classifier (design 5.4 "Offline metric"; plan 7.4).

On one window (validation or test) Evaluation holds what design 5.4 asks for: macro-F1 (the
optimizing metric, design 2), accuracy, top-3 coverage (the true section is among the three most
probable), per-class precision, recall, F1 and support, and the confusion matrix (rows: true
section, columns: predicted). Every class of the section map is scored, also one without
examples in the window (its F1 is 0), so two models are always compared on the same classes.

metrics() is the flat dict train_classifier will log to MLflow (plan 8); report() is the text the
command line prints.
"""

from collections.abc import Sequence
from dataclasses import dataclass

import numpy as np
import pandas as pd
from sklearn.metrics import (
    accuracy_score,
    confusion_matrix,
    f1_score,
    precision_recall_fscore_support,
)

TOP_K = 3


@dataclass(frozen=True)
class Evaluation:
    """The scores of one classifier on one window."""

    examples: int
    macro_f1: float
    accuracy: float
    top3: float
    per_class: pd.DataFrame
    confusion: pd.DataFrame

    def metrics(self, prefix: str = "") -> dict[str, float]:
        """Returns the scores as a flat dict: macro_f1, accuracy, top3, f1_<class>, recall_<class>."""
        flat = {"macro_f1": self.macro_f1, "accuracy": self.accuracy, "top3": self.top3}
        for c, row in self.per_class.iterrows():
            flat[f"f1_{c}"] = float(row.f1)
            flat[f"recall_{c}"] = float(row.recall)
        return {f"{prefix}{k}": v for k, v in flat.items()}

    def report(self, title: str) -> str:
        """Returns the scores, the per-class table and the confusion matrix as text."""
        head = (f"{title}: {self.examples} examples  macro-F1 {self.macro_f1:.3f}  accuracy {self.accuracy:.3f}  "
                f"top-3 {self.top3:.3f}")
        return "\n".join([head, self.per_class.round(3).to_string(), "confusion (rows true, columns predicted):",
                          self.confusion.to_string()])


def evaluate(classes: Sequence[str], labels: Sequence[str], predicted: Sequence[str], proba: np.ndarray) -> Evaluation:
    """Takes the classes in probability order, the true and the predicted sections and the
    probabilities (rows × classes); returns the Evaluation. No examples is an error."""
    classes, labels, predicted = list(classes), list(labels), list(predicted)
    if not labels:
        raise ValueError("no examples to evaluate")
    precision, recall, f1, support = precision_recall_fscore_support(labels, predicted, labels=classes, zero_division=0)
    per_class = pd.DataFrame({"precision": precision, "recall": recall, "f1": f1, "support": support}, index=classes)
    confusion = pd.DataFrame(confusion_matrix(labels, predicted, labels=classes), index=classes, columns=classes)
    return Evaluation(
        examples=len(labels),
        macro_f1=float(f1_score(labels, predicted, labels=classes, average="macro", zero_division=0)),
        accuracy=float(accuracy_score(labels, predicted)),
        top3=top_k_coverage(classes, labels, proba),
        per_class=per_class,
        confusion=confusion,
    )


def top_k_coverage(classes: Sequence[str], labels: Sequence[str], proba: np.ndarray, k: int = TOP_K) -> float:
    """Returns the share of rows whose true class is among the k most probable (ties: class order)."""
    index = {c: i for i, c in enumerate(classes)}
    top = np.argsort(-np.asarray(proba), axis=1, kind="stable")[:, :k]
    return float(np.mean([index.get(label, -1) in row for label, row in zip(labels, top, strict=True)]))
