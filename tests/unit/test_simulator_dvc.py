"""Checks of the DVC that runs inside the newsroom-simulator image (design 5.2): its pinned
requirements agree with uv.lock, so the container and `make dvc-push` write the same data version."""

import re
import tomllib
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
SIMULATOR = REPO / "services" / "newsroom-simulator"


def pins() -> dict[str, str]:
    """Returns the name → version pins of the image's DVC requirements file."""
    lines = (SIMULATOR / "dvc" / "requirements.txt").read_text().splitlines()
    found = (re.fullmatch(r"([A-Za-z0-9._-]+)==(\S+)", line.strip()) for line in lines)
    return {m.group(1).lower().replace("_", "-"): m.group(2) for m in found if m}


def locked() -> dict[str, str]:
    """Returns the name → version map of every package in uv.lock."""
    packages = tomllib.loads((REPO / "uv.lock").read_text())["package"]
    return {p["name"].lower().replace("_", "-"): p["version"] for p in packages}


def test_dvc_versions_are_the_reference_stack() -> None:
    """The image installs DVC 3.67.1 with dvc-s3 3.3.0, the versions of the reference stack."""
    assert pins()["dvc"] == "3.67.1"
    assert pins()["dvc-s3"] == "3.3.0"


def test_every_pin_equals_the_lock() -> None:
    """Each package of the image has the version uv.lock holds; regenerate the file if this fails."""
    lock = locked()
    differ = {name: (version, lock.get(name)) for name, version in pins().items() if lock.get(name) != version}
    assert not differ, differ


def test_container_points_dvc_at_minio_by_its_service_name() -> None:
    """config.local, mounted over .dvc/config.local, sends the minio remote to minio:9000 and holds no credentials."""
    text = (SIMULATOR / "dvc" / "config.local").read_text()
    assert "endpointurl = http://minio:9000" in text
    assert not re.search(r"access_key|secret", text, re.IGNORECASE)
