"""Unit tests for the DVC setup committed to git: remote on MinIO without credentials, corpus pointer,
ignore rules (design 5.2 Versioning, 6.4 Secrets)."""

import configparser
import subprocess
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parents[2]
CONFIG = REPO / ".dvc" / "config"
POINTER = REPO / "data" / "external" / "guardian.dvc"


def dvc_config() -> configparser.ConfigParser:
    """Returns the committed .dvc/config parsed as INI."""
    parser = configparser.ConfigParser()
    parser.read(CONFIG)
    return parser


def test_default_remote_is_the_dvc_bucket_on_minio() -> None:
    """The default remote is s3://dvc/… with a MinIO endpoint."""
    config = dvc_config()
    remote = config["core"]["remote"]
    section = config[f"'remote \"{remote}\"'"]
    assert section["url"].startswith("s3://dvc/")
    assert section["endpointurl"].startswith("http://")


def test_committed_config_holds_no_credentials() -> None:
    """Keys come from the environment at run time (make dvc-push), never from .dvc/config."""
    text = CONFIG.read_text()
    for key in ("access_key_id", "secret_access_key", "session_token", "credentialpath"):
        assert key not in text


def test_corpus_pointer_describes_one_directory() -> None:
    """data/external/guardian.dvc points at the whole corpus folder; its md5 is the data version."""
    outs = yaml.safe_load(POINTER.read_text())["outs"]
    assert len(outs) == 1
    assert outs[0]["path"] == "guardian"
    assert outs[0]["md5"].endswith(".dir")


def test_dvc_ignores_partitions_being_written() -> None:
    """Hidden temporary folders of news.raw never enter a data version."""
    assert ".date=*.tmp-*" in (REPO / ".dvcignore").read_text().splitlines()


def test_git_sees_the_pointer_but_not_the_data() -> None:
    """The .dvc file and DVC's own .gitignore are visible to git; the partitions are ignored."""

    def ignored(path: str) -> bool:
        """Returns True when git would ignore the path."""
        return subprocess.run(["git", "check-ignore", "-q", path], cwd=REPO, check=False).returncode == 0

    assert not ignored("data/external/guardian.dvc")
    assert not ignored("data/external/.gitignore")
    assert ignored("data/external/guardian/date=2026-07-01/page-1.json")
