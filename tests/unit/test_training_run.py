"""Unit tests of news.training.run: one run fits the baseline and the model on the same split and
reports them (plan 7.4)."""

from datetime import UTC, date, datetime

import pytest
from training_toy import AS_OF, CLASSES, SPLIT, dataset

from news.training.run import TrainingRun
from news.training.split import V1_AS_OF, TimeSplit


def test_both_classifiers_on_one_split() -> None:
    """One build at as_of (loaded_until), the same sizes for both, every window scored."""
    data = dataset()
    report = TrainingRun(data, CLASSES).run(split=SPLIT)
    assert data.built == [AS_OF] and report.sizes == {"train": 50, "validation": 15, "test": 15}
    assert list(report.results) == ["keyword", "tfidf"]
    assert all(r.test.examples == 15 and r.validation.examples == 15 for r in report.results.values())
    assert report.results["tfidf"].test.macro_f1 > 0 and "class_weight" in report.results["tfidf"].params


def test_the_defaults_are_fitted_on_train_labels_only() -> None:
    """Validation and test are all sport here, yet the prior is the train share: 2/5 sport, 1/5 arts."""
    data = dataset()
    data.frame.loc[data.frame.published_at >= datetime(2026, 9, 21, tzinfo=UTC), "label"] = "sport"
    report = TrainingRun(data, CLASSES).run(split=SPLIT, models=["keyword"])
    assert report.defaults.priors["sport"] == pytest.approx(0.4) and report.defaults.priors["arts"] == pytest.approx(0.2)


def test_the_report_compares_the_model_with_the_baseline() -> None:
    """The comparison line gives the test macro-F1 of tfidf and its gain over keyword."""
    report = TrainingRun(dataset(), CLASSES).run(split=SPLIT)
    (line,) = report.comparison()
    assert line.startswith("tfidf: test macro-F1") and "over keyword" in line
    assert "=== keyword" in report.report() and "confusion" in report.report()


def test_an_empty_window_is_an_error() -> None:
    """A split whose test window has no examples stops the run."""
    late = TimeSplit(date(2026, 9, 21), date(2026, 10, 1), date(2026, 10, 5))
    with pytest.raises(ValueError, match="test"):
        TrainingRun(dataset(), CLASSES).run(split=late)


def test_the_split_of_as_of() -> None:
    """The as_of of model v1 gives the v1 windows; another as_of the retraining windows."""
    assert TimeSplit.for_as_of(V1_AS_OF) == TimeSplit.model_v1()
    assert TimeSplit.for_as_of(datetime(2026, 11, 30, 23, tzinfo=UTC)).test_start == date(2026, 11, 16)
