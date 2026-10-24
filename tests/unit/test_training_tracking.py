"""Unit tests of the lineage of a tracked run, news.training.tracking.GitState and Lineage (plan 8.3)."""

import subprocess
from datetime import UTC, datetime
from pathlib import Path

import pytest

from news.sections import SectionMap
from news.training.tracking import GitState, Lineage, LineageError

GIT = ["git", "-c", "user.name=test", "-c", "user.email=test@example.invalid"]


def repo(tmp_path: Path) -> tuple[Path, str]:
    """A git repository with one committed file; returns it and its HEAD."""
    subprocess.run([*GIT, "init", "-q", str(tmp_path)], check=True)
    (tmp_path / "a.txt").write_text("a")
    subprocess.run([*GIT, "-C", str(tmp_path), "add", "a.txt"], check=True)
    subprocess.run([*GIT, "-C", str(tmp_path), "commit", "-q", "-m", "a"], check=True)
    head = subprocess.run(["git", "-C", str(tmp_path), "rev-parse", "HEAD"], capture_output=True, text=True, check=True)
    return tmp_path, head.stdout.strip()


def test_the_commit_is_head_and_a_changed_tracked_file_is_dirty(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """Without an override the commit is HEAD; editing a tracked file sets dirty."""
    monkeypatch.delenv("GIT_COMMIT", raising=False)
    path, head = repo(tmp_path)
    assert GitState.read(path) == GitState(head, False)
    (path / "a.txt").write_text("changed")
    assert GitState.read(path) == GitState(head, True)


def test_an_untracked_file_is_dirty_an_ignored_one_is_not(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """A module the commit lacks (untracked) sets dirty; a git-ignored file (.env, data) does not."""
    monkeypatch.delenv("GIT_COMMIT", raising=False)
    path, _ = repo(tmp_path)
    (path / ".gitignore").write_text(".env\n")
    subprocess.run([*GIT, "-C", str(path), "add", ".gitignore"], check=True)
    subprocess.run([*GIT, "-C", str(path), "commit", "-q", "-m", "ignore"], check=True)
    (path / ".env").write_text("SECRET=x")
    assert GitState.read(path).dirty is False
    (path / "src").mkdir()
    (path / "src" / "module.py").write_text("x = 1")
    assert GitState.read(path).dirty is True


def test_a_given_commit_must_be_head(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """--git-commit or GIT_COMMIT (also a short hash) is accepted at HEAD and refused elsewhere."""
    monkeypatch.delenv("GIT_COMMIT", raising=False)
    path, head = repo(tmp_path)
    assert GitState.read(path, commit=head[:7]).commit == head[:7]
    monkeypatch.setenv("GIT_COMMIT", "0" * 40)
    with pytest.raises(LineageError, match="repository is at"):
        GitState.read(path)


def test_without_git_the_commit_comes_from_the_environment(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """Outside a repository (the trainer image) GIT_COMMIT is the commit and GIT_DIRTY the flag
    (unknown without it); without GIT_COMMIT the run has no commit and is refused."""
    monkeypatch.setenv("GIT_COMMIT", "abc1234")
    monkeypatch.delenv("GIT_DIRTY", raising=False)
    assert GitState.read(tmp_path) == GitState("abc1234", None)
    monkeypatch.setenv("GIT_DIRTY", "false")
    assert GitState.read(tmp_path) == GitState("abc1234", False)
    monkeypatch.delenv("GIT_COMMIT")
    with pytest.raises(LineageError, match="no git commit"):
        GitState.read(tmp_path)


def test_the_tags_name_code_data_and_feature_versions() -> None:
    """Every identifier of design 6.4 is a tag; the section map carries its version and digest."""
    section_map = SectionMap.load()
    lineage = Lineage.collect(GitState("abc1234", None), "74bd8966", Path("data/training/as_of=2026-10-01T00.parquet.dvc"),
                              datetime(2026, 10, 1, tzinfo=UTC), section_map)
    assert lineage.tags() == {
        "git_commit": "abc1234", "git_dirty": "unknown", "data_version": "74bd8966",
        "dvc_file": "as_of=2026-10-01T00.parquet.dvc", "as_of": "2026-10-01T00:00:00+00:00",
        "feature_service": "section_classifier_v1", "feature_version": "v2",
        "section_map_version": f"{section_map.version}:{section_map.digest}", "keyword_lexicon_version": "1",
    }
