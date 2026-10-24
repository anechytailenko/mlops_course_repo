"""Parity of the replayed newsroom with the Guardian corpus (plan 5T, T6): after Init OLTP, Init
lakehouse, Publish all and the hourly run, entity_df from clean.articles on MinIO holds, for the
cold-start window, exactly the corpus set: the same articles with the same text_hash, label,
author and event_timestamp. Read only; needs make up, the corpus in data/external/guardian and a
replayed newsroom, otherwise skipped."""

import os
from datetime import UTC, datetime

import pytest

from news.clean import CleanArticlesTable
from news.features.entity_df import (
    CORPUS_ROOT,
    CorpusExamples,
    NewsroomExamples,
    parity,
)
from news.sections import SectionMap

pytestmark = pytest.mark.integration


def test_newsroom_examples_equal_the_corpus_set() -> None:
    """Every corpus example of July-September is a newsroom example with the same key columns."""
    if not CORPUS_ROOT.exists():
        pytest.skip("no local corpus")
    newsroom = NewsroomExamples(CleanArticlesTable.from_env(os.environ)).build()
    if newsroom.empty:
        pytest.skip("clean.articles holds no publication: run Init OLTP, Init lakehouse and Publish all")
    report = parity(newsroom, CorpusExamples(CORPUS_ROOT, SectionMap.load()).build())
    assert (report["only_newsroom_count"], report["only_corpus_count"], report["different_count"]) == (0, 0, 0), report
    assert report["same"] == report["corpus"] > 0


def test_model_v1_at_as_of_2026_10_01_is_the_corpus_set_final_by_then() -> None:
    """Model v1 trains with as_of = 2026-10-01 (design 5.4): every corpus example whose label was
    final by then (published before 2026-09-30 00:00 + 24 h), nothing published later."""
    if not CORPUS_ROOT.exists():
        pytest.skip("no local corpus")
    as_of = datetime(2026, 10, 1, tzinfo=UTC)
    v1 = NewsroomExamples(CleanArticlesTable.from_env(os.environ)).build(as_of)
    if v1.empty:
        pytest.skip("clean.articles holds no publication: run Init OLTP, Init lakehouse and Publish all")
    corpus = CorpusExamples(CORPUS_ROOT, SectionMap.load()).build()
    final = corpus[corpus.final_at <= as_of]
    assert sorted(v1.article_id) == sorted(final.article_id)
    assert (v1.final_at <= as_of).all() and len(final) < len(corpus)
