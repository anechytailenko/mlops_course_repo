"""Unit tests of news.training.evaluate: the offline metrics of design 5.4 (plan 7.4)."""

import numpy as np
import pytest

from news.training.evaluate import evaluate, top_k_coverage

CLASSES = ["a", "b", "c", "d"]
LABELS = ["a", "a", "b", "c"]
PREDICTED = ["a", "b", "b", "b"]
PROBA = np.array([[0.7, 0.1, 0.1, 0.1],
                  [0.3, 0.4, 0.2, 0.1],
                  [0.1, 0.6, 0.2, 0.1],
                  [0.3, 0.4, 0.0, 0.3]])


def test_the_scores_of_a_hand_counted_example() -> None:
    """a: P 1, R 0.5; b: P 1/3, R 1; c: 0; d has no example and still counts in macro-F1 (as 0)."""
    got = evaluate(CLASSES, LABELS, PREDICTED, PROBA)
    assert got.examples == 4 and got.accuracy == 0.5
    assert got.macro_f1 == pytest.approx((2 / 3 + 0.5 + 0 + 0) / 4)
    assert got.per_class.loc["a", ["precision", "recall"]].tolist() == [1.0, 0.5]
    assert got.per_class.loc["b", "precision"] == pytest.approx(1 / 3) and got.per_class.loc["d", "support"] == 0
    assert got.top3 == 0.75


def test_the_confusion_matrix_has_true_rows_and_predicted_columns() -> None:
    """Every class is a row and a column, in the order given."""
    confusion = evaluate(CLASSES, LABELS, PREDICTED, PROBA).confusion
    assert list(confusion.index) == list(confusion.columns) == CLASSES
    assert confusion.loc["a"].tolist() == [1, 1, 0, 0] and confusion.loc["c"].tolist() == [0, 1, 0, 0]


def test_top_k_breaks_ties_in_class_order() -> None:
    """Row 4 has a and d tied at 0.3: a (earlier) takes the second place, so d is out of the top 2."""
    assert top_k_coverage(CLASSES, ["d"], PROBA[3:], k=2) == 0
    assert top_k_coverage(CLASSES, ["a"], PROBA[3:], k=2) == 1


def test_metrics_are_flat_and_prefixed_and_the_report_is_text() -> None:
    """metrics() is what MLflow will log; report() names the window and holds the matrix."""
    got = evaluate(CLASSES, LABELS, PREDICTED, PROBA)
    metrics = got.metrics("test_")
    assert metrics["test_macro_f1"] == got.macro_f1 and metrics["test_recall_a"] == 0.5 and "test_f1_d" in metrics
    assert got.report("test").startswith("test: 4 examples")


def test_no_examples_is_an_error() -> None:
    """An empty window cannot be scored."""
    with pytest.raises(ValueError):
        evaluate(CLASSES, [], [], np.zeros((0, 4)))
