"""The reset of the lakehouse behind the *Init lakehouse* button: the steps of the DAG lakehouse_init
(design 6.2 "Simulator"; plan 5.9).

    pause_cdc → reset_scheduler → reset_slot → purge_lake → resume_cdc

newsroom_cdc_hourly is paused first and the reset waits for its running run, so no task writes
while the lakehouse is emptied. Its runs are deleted, so Airflow forgets every hour; the slot
lake_cdc is dropped and created again, so it streams only changes from now on; the layers raw,
staging, clean and features are deleted from the bucket lake. Unpaused without runs, the DAG
catches up from start_date: its first run takes a new snapshot of newsroom, the next ones write
their hours again. The demo batch of the quality gate (raw/_demo_bad) is kept.
"""

import os
import time
from collections.abc import Callable, Mapping

import psycopg

from news.airflow_client import AirflowClient
from news.cdc.slot import ReplicationSlot
from news.config import NEWSROOM_DATABASE, PostgresSettings
from news.lake import ObjectStore, S3Store

CDC_DAG = "newsroom_cdc_hourly"
PURGED_PREFIXES = ("raw/newsroom/", "staging/", "clean/", "features/")
AIRFLOW_URL = "http://airflow-apiserver:8080"


class LakehouseReset:
    """The five steps of lakehouse_init, each a method returning a report for the task log. Airflow,
    the slot and the store are injected, so unit tests pass fakes."""

    def __init__(self, airflow: AirflowClient, slot: ReplicationSlot, store: ObjectStore, dag_id: str = CDC_DAG,
                 prefixes: tuple[str, ...] = PURGED_PREFIXES, sleep: Callable[[float], None] = time.sleep,
                 timeout: float = 900.0) -> None:
        """Takes a logged-in Airflow client, the slot, the lake bucket, the CDC DAG, the prefixes to
        delete, and how to wait for a running run (sleep, at most timeout seconds)."""
        self.airflow = airflow
        self.slot = slot
        self.store = store
        self.dag_id = dag_id
        self.prefixes = prefixes
        self.sleep = sleep
        self.timeout = timeout

    @classmethod
    def from_env(cls, env: Mapping[str, str] = os.environ) -> "LakehouseReset":
        """The reset of the real pipeline: Airflow as AIRFLOW_ADMIN_USER, the slot as lake_cdc, MinIO."""
        airflow = AirflowClient(env.get("AIRFLOW_API_URL", AIRFLOW_URL))
        airflow.login(env.get("AIRFLOW_ADMIN_USER", "admin"), env["AIRFLOW_ADMIN_PASSWORD"])
        cdc = PostgresSettings.cdc_from_env(env)
        slot = ReplicationSlot(lambda: psycopg.connect(cdc.conninfo(NEWSROOM_DATABASE), autocommit=True))
        return cls(airflow, slot, S3Store.from_env(env))

    def pause_cdc(self) -> dict:
        """Pauses the CDC DAG and waits until none of its runs is running; TimeoutError after timeout."""
        self.airflow.pause(self.dag_id)
        waited = 0.0
        while running := self.airflow.all_runs(self.dag_id, ("running",)):
            if waited >= self.timeout:
                raise TimeoutError(f"{self.dag_id} still runs {running[0].run_id} after {self.timeout:.0f} s")
            self.sleep(5.0)
            waited += 5.0
        return {"paused": self.dag_id, "waited_s": waited}

    def reset_scheduler(self) -> dict:
        """Deletes every run of the CDC DAG, so the scheduler starts again from start_date."""
        runs = self.airflow.all_runs(self.dag_id)
        for run in runs:
            self.airflow.delete_run(self.dag_id, run.run_id)
        return {"deleted_runs": len(runs)}

    def reset_slot(self) -> dict:
        """Drops the slot, losing the WAL it held, and creates it at the current WAL position."""
        dropped = self.slot.drop()
        self.slot.create()
        return {"slot": self.slot.name, "dropped": dropped, "created": True}

    def purge_lake(self) -> dict:
        """Deletes every object under the purged prefixes and returns the count per prefix."""
        return {prefix: self.store.delete(self.store.keys(prefix)) for prefix in self.prefixes}

    def resume_cdc(self) -> dict:
        """Unpauses the CDC DAG; with no runs left it catches up from start_date."""
        self.airflow.unpause(self.dag_id)
        return {"unpaused": self.dag_id}
