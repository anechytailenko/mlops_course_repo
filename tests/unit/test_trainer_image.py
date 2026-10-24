"""Unit checks of the training path of Airflow (plan 8.5): the trainer image is built from uv.lock
with pinned bases and no secrets, docker.sock reaches only docker-proxy, and the DAG train_classifier
runs its steps in that image in the planned order with the MinIO credentials kept private."""

import ast
import re
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
DOCKERFILE = (ROOT / "docker" / "trainer" / "Dockerfile").read_text()
DOCKERIGNORE = (ROOT / ".dockerignore").read_text().split()
COMPOSE_FILE = yaml.safe_load((ROOT / "docker-compose.yml").read_text())
COMPOSE, NETWORKS = COMPOSE_FILE["services"], COMPOSE_FILE["networks"]
DAG = (ROOT / "dags" / "train_classifier.py").read_text()


def test_the_image_is_the_locked_environment_on_pinned_bases() -> None:
    """Every FROM names an exact version; dependencies come from uv.lock (--frozen), without dev tools."""
    bases = re.findall(r"^FROM (\S+)", DOCKERFILE, flags=re.MULTILINE)
    assert bases and all(re.search(r":\d+\.\d+\.\d+", b) for b in bases)
    assert "uv sync --frozen --no-dev" in DOCKERFILE and "COPY pyproject.toml uv.lock" in DOCKERFILE


def test_the_lineage_is_baked_in_and_the_process_is_not_root() -> None:
    """GIT_COMMIT and GIT_DIRTY are build arguments turned into the environment; USER is not root."""
    assert "ARG GIT_COMMIT" in DOCKERFILE and "GIT_COMMIT=${GIT_COMMIT}" in DOCKERFILE
    assert "GIT_DIRTY=${GIT_DIRTY}" in DOCKERFILE
    (user,) = re.findall(r"^USER (\S+)", DOCKERFILE, flags=re.MULTILINE)
    assert user not in {"root", "0"}


def test_no_secret_or_data_enters_the_build_context() -> None:
    """.env, the git folder, data and local environments are excluded; DVC talks to minio inside compose."""
    assert {".env", ".git", "data", ".venv", "feature_repo/data"} <= set(DOCKERIGNORE)
    assert "dvc remote modify --local minio endpointurl http://minio:9000" in DOCKERFILE
    assert "core.no_scm true" in DOCKERFILE


def test_only_docker_proxy_sees_the_docker_socket() -> None:
    """The socket is mounted read-only into docker-proxy alone; the proxy is not published to the
    host, opens no volumes or networks, and only airflow-scheduler shares its internal network."""
    holders = [name for name, s in COMPOSE.items() if any("docker.sock" in str(v) for v in s.get("volumes", []))]
    assert holders == ["docker-proxy"]
    proxy = COMPOSE["docker-proxy"]
    assert proxy["volumes"] == ["/var/run/docker.sock:/var/run/docker.sock:ro"] and "ports" not in proxy
    assert proxy["image"] == "tecnativa/docker-socket-proxy:v0.4.1"
    assert {k: proxy["environment"][k] for k in ("VOLUMES", "NETWORKS")} == {"VOLUMES": 0, "NETWORKS": 0}
    members = sorted(name for name, s in COMPOSE.items() if "docker-api" in s.get("networks", []))
    assert members == ["airflow-scheduler", "docker-proxy"] and proxy["networks"] == ["docker-api"]
    assert NETWORKS["docker-api"]["internal"] is True
    assert COMPOSE["airflow-scheduler"]["environment"]["TRAINER_DOCKER_URL"] == "tcp://docker-proxy:2375"


def test_the_dag_runs_the_steps_in_order_in_the_trainer_image() -> None:
    """resolve_as_of → wait_for_load → snapshot → train_and_log → register; the last three are
    trainer() tasks that call the three command lines with --json."""
    tree = ast.parse(DAG)
    calls = {node.args[0].value: node for node in ast.walk(tree)
             if isinstance(node, ast.Call) and getattr(node.func, "id", "") == "trainer"}
    assert set(calls) == {"snapshot", "train_and_log", "register"}
    modules = {name: [e.value for e in call.args[1].elts if isinstance(e, ast.Constant)] for name, call in calls.items()}
    assert modules["snapshot"][:4] == ["python", "-m", "news.training.snapshot", "export"]
    assert modules["train_and_log"][:4] == ["python", "-m", "news.training.run", "--track"]
    assert modules["register"][:4] == ["python", "-m", "news.training.registry", "register"]
    assert all(m[-1] == "--json" for m in modules.values())
    assert "wait_for_load(as_of) >> snapshot >> train_and_log >> register" in DAG
    assert 'schedule="0 2 * * 1"' in DAG and "catchup=False" in DAG


def test_the_minio_credentials_are_private_environment_only() -> None:
    """MINIO_ROOT_* are passed as private_environment (never rendered or stored), not environment."""
    tree = ast.parse(DAG)
    (operator,) = [n for n in ast.walk(tree) if isinstance(n, ast.Call) and getattr(n.func, "id", "") == "DockerOperator"]
    keywords = {k.arg: k.value for k in operator.keywords}
    public = [k.value for k in keywords["environment"].keys]
    private = [k.value for k in keywords["private_environment"].keys]
    assert private == ["MINIO_ROOT_USER", "MINIO_ROOT_PASSWORD"] and not any("ROOT" in k for k in public)
    assert isinstance(keywords["mount_tmp_dir"], ast.Constant) and keywords["mount_tmp_dir"].value is False
