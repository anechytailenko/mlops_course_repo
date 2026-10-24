"""Integration test: a DVC project pushes to the dvc bucket on MinIO and pulls the same bytes back (make up)."""

import os
import shutil
import subprocess
import sys
import uuid
from pathlib import Path

import pytest

from news.config import MinioSettings

pytestmark = pytest.mark.integration


def dvc(project: Path, env: dict[str, str], *args: str) -> None:
    """Runs one dvc command in the project with the given environment; fails the test on error."""
    subprocess.run([sys.executable, "-m", "dvc", *args], cwd=project, env=env, check=True, capture_output=True)


def test_push_then_pull_restores_the_data(tmp_path: Path, s3: object) -> None:
    """A throwaway project under s3://dvc/_tests/<id> pushes a folder, loses it and its cache, pulls it back
    byte for byte; the test objects are removed afterwards."""
    settings = MinioSettings.from_env(os.environ)
    prefix = f"_tests/{uuid.uuid4().hex[:8]}"
    env = {**os.environ, "AWS_ACCESS_KEY_ID": settings.access_key, "AWS_SECRET_ACCESS_KEY": settings.secret_key}
    subprocess.run(["git", "init", "-q"], cwd=tmp_path, check=True)
    dvc(tmp_path, env, "init", "-q")
    dvc(tmp_path, env, "remote", "add", "-d", "minio", f"s3://dvc/{prefix}")
    dvc(tmp_path, env, "remote", "modify", "minio", "endpointurl", settings.endpoint)
    corpus = tmp_path / "guardian" / "date=2026-07-01"
    corpus.mkdir(parents=True)
    (corpus / "page-1.json").write_bytes(b'{"response": {"status": "ok"}}')
    try:
        dvc(tmp_path, env, "add", "guardian")
        dvc(tmp_path, env, "push")
        shutil.rmtree(tmp_path / "guardian")
        shutil.rmtree(tmp_path / ".dvc" / "cache")
        dvc(tmp_path, env, "pull")
        assert (corpus / "page-1.json").read_bytes() == b'{"response": {"status": "ok"}}'
    finally:
        listed = s3.list_objects_v2(Bucket="dvc", Prefix=prefix).get("Contents", [])
        for item in listed:
            s3.delete_object(Bucket="dvc", Key=item["Key"])
