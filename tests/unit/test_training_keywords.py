"""Unit tests of news.training.keywords: the keyword baseline (design 5.4; plan 7.2)."""

import numpy as np
import pandas as pd
import pytest

from news.sections import SectionMap
from news.training.keywords import KeywordClassifier, load_keywords

CLASSES = SectionMap.load().classes


def texts(*values: str) -> pd.DataFrame:
    """Returns a features frame with only the text column."""
    return pd.DataFrame({"text": list(values)})


@pytest.fixture
def rule() -> KeywordClassifier:
    """The baseline with the project keywords, fitted on labels where sport is most frequent."""
    return KeywordClassifier(load_keywords(), CLASSES).fit(texts("x", "y", "z", "w"), ["sport", "sport", "arts", "business"])


def test_every_class_of_the_section_map_has_keywords() -> None:
    """configs/keyword_lexicon.yaml and configs/section_map.yaml name the same classes."""
    assert set(load_keywords()) == set(CLASSES)


def test_the_class_with_most_matches_wins(rule: KeywordClassifier) -> None:
    """Whole words, any case; a phrase counts as one match."""
    got = rule.predict(texts("Heatwave and DROUGHT: climate crisis hits farms",
                             "Starmer tells parliament the government will act",
                             "Netflix drama series renewed for a second episode"))
    assert list(got) == ["environment", "politics", "screen"]


def test_whole_words_only(rule: KeywordClassifier) -> None:
    """'goalkeeper' is not 'goal', 'artist' is in arts, 'artistic' is not."""
    counts = rule.matches(["goalkeeper artistic"])
    assert counts.sum() == 0


def test_no_match_gives_the_prior_and_the_most_frequent_class(rule: KeywordClassifier) -> None:
    """A text without keywords: probabilities = training prior, answer = sport."""
    proba = rule.predict_proba(texts("Zzz qqq"))
    assert proba[0] == pytest.approx(rule.prior) and rule.predict(texts("Zzz qqq"))[0] == "sport"


def test_probabilities_are_shares_and_ties_go_to_the_prior(rule: KeywordClassifier) -> None:
    """One sport and one arts match: 0.5 each, and sport (higher prior) wins the tie."""
    proba = rule.predict_proba(texts("football album"))[0]
    assert proba[CLASSES.index("sport")] == proba[CLASSES.index("arts")] == 0.5
    assert np.isclose(proba.sum(), 1) and rule.predict(texts("football album"))[0] == "sport"


def test_a_class_without_keywords_is_rejected() -> None:
    """Every output class must have a rule."""
    with pytest.raises(ValueError):
        KeywordClassifier({"sport": ["goal"]}, ["sport", "arts"])
