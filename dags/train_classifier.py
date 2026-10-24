"""DAG train_classifier: weekly training of the section classifier (design F9, 5.4, 6.1 "Version point";
plan 8.5).

Every Monday at 02:00 UTC, or by hand with the parameter as_of (that is how model v1 is retrained:
as_of = 2026-10-01):

    resolve_as_of:  as_of = the parameter, else the end of the data interval, else the run time,
                    cut to the whole hour
    wait_for_load:  sensor (reschedule): the lakehouse is loaded up to as_of (news.features.loaded),
                    so training_dataset at as_of is final
    snapshot:       training_dataset at as_of (Feast point-in-time join) exported to DVC and pushed
    train_and_log:  both classifiers trained from that snapshot and logged to MLflow (one parent run,
                    nested keyword and tfidf) with git_commit and data_version
    register:       the tfidf run registered as a version of news-section-classifier (@champion only
                    for the first clean version ≥ baseline + 0.10, else @challenger)

The last three run in the trainer image (docker/trainer, make trainer-image: uv.lock and the code of
one commit, GIT_COMMIT and GIT_DIRTY baked in) through DockerOperator and the docker-proxy service,
so Airflow's environment never mixes with Feast, MLflow and scikit-learn. They share the named
volume newsroom-training (data/training) and pass only small values through XCom: the last line of
each command is one JSON object (as_of, dvc_file, data_version; run ids; version and alias).
building training_dataset and exporting it are one task, because a DataFrame does not cross
containers. MinIO credentials go through private_environment, which is never rendered or stored.
catchup is off: a missed week is not trained afterwards; the quality alert triggers a run (step 10).
"""

import os
from datetime import UTC, datetime, timedelta

from airflow.providers.docker.operators.docker import DockerOperator
from airflow.sdk import Param, dag, get_current_context, task
from docker.types import Mount

TRAINER_IMAGE = os.environ.get("TRAINER_IMAGE", "newsroom-trainer:latest")
DOCKER_URL = os.environ.get("TRAINER_DOCKER_URL", "tcp://docker-proxy:2375")
NETWORK = os.environ.get("TRAINER_NETWORK", "newsroom_default")
TRAINING_VOLUME = "newsroom-training"
AS_OF = "{{ ti.xcom_pull(task_ids='resolve_as_of') }}"
SNAPSHOT = "{{ macros.json.loads(ti.xcom_pull(task_ids='snapshot'))['dvc_file'] }}"
TFIDF_RUN = "{{ macros.json.loads(ti.xcom_pull(task_ids='train_and_log'))['run_ids']['tfidf'] }}"


def trainer(task_id: str, command: list[str]) -> DockerOperator:
    """Returns a task that runs command in the trainer image; the last output line goes to XCom."""
    return DockerOperator(
        task_id=task_id,
        image=TRAINER_IMAGE,
        command=command,
        docker_url=DOCKER_URL,
        network_mode=NETWORK,
        mounts=[Mount(target="/app/data/training", source=TRAINING_VOLUME, type="volume")],
        mount_tmp_dir=False,
        auto_remove="success",
        environment={"MINIO_ENDPOINT": "http://minio:9000", "MLFLOW_TRACKING_URI": "http://mlflow:5000",
                     "MLFLOW_ENABLE_PROXY_MULTIPART_DOWNLOAD": "false"},
        private_environment={"MINIO_ROOT_USER": os.environ.get("MINIO_ROOT_USER", ""),
                             "MINIO_ROOT_PASSWORD": os.environ.get("MINIO_ROOT_PASSWORD", "")},
        do_xcom_push=True,
    )


@dag(
    dag_id="train_classifier",
    schedule="0 2 * * 1",
    start_date=datetime(2026, 11, 30, tzinfo=UTC),
    catchup=False,
    max_active_runs=1,
    default_args={"retries": 1, "retry_delay": timedelta(minutes=5)},
    params={"as_of": Param(None, type=["null", "string"], description="training time, e.g. 2026-10-01 (default: end of the interval)")},
    tags=["training", "mlflow", "dvc"],
    doc_md=__doc__,
)
def train_classifier() -> None:
    """Builds the DAG: resolve_as_of >> wait_for_load >> snapshot >> train_and_log >> register."""

    @task
    def resolve_as_of() -> str:
        """Returns as_of as an ISO time in UTC, cut to the hour: the parameter, else the end of the
        data interval, else the time the run was created (a manual run has no interval)."""
        context = get_current_context()
        given = context["params"].get("as_of")
        moment = datetime.fromisoformat(given) if given else (context.get("data_interval_end") or context["dag_run"].run_after)
        moment = moment.replace(tzinfo=UTC) if moment.tzinfo is None else moment.astimezone(UTC)
        return moment.replace(minute=0, second=0, microsecond=0).isoformat()

    @task.sensor(poke_interval=600, timeout=6 * 3600, mode="reschedule")
    def wait_for_load(as_of: str) -> bool:
        """True once clean.articles is loaded up to as_of (the end of the last loaded hour ≥ as_of)."""
        from news.cdc.raw import RawChangeWriter
        from news.clean import CleanArticlesTable
        from news.features.loaded import loaded_until
        from news.lake import S3Store

        loaded = loaded_until(RawChangeWriter(S3Store.from_env(os.environ)), CleanArticlesTable.from_env(os.environ))
        print({"as_of": as_of, "loaded_until": loaded and loaded.isoformat()})
        return loaded is not None and loaded >= datetime.fromisoformat(as_of)

    as_of = resolve_as_of()
    snapshot = trainer("snapshot", ["python", "-m", "news.training.snapshot", "export", "--as-of", AS_OF, "--json"])
    train_and_log = trainer("train_and_log", ["python", "-m", "news.training.run", "--track", "--snapshot", SNAPSHOT, "--json"])
    register = trainer("register", ["python", "-m", "news.training.registry", "register", TFIDF_RUN, "--json"])
    wait_for_load(as_of) >> snapshot >> train_and_log >> register


train_classifier()
