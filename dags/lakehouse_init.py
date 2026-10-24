"""DAG lakehouse_init: reset the lakehouse, the button *Init lakehouse* (design 6.2; plan 5.9).

Manual only (no schedule): newsroom-simulator triggers it through the Airflow REST API when the admin
presses *Init lakehouse* on newsroom-web. Each task is one step of news.lake_reset.LakehouseReset:

    pause_cdc → reset_scheduler → reset_slot → purge_lake → resume_cdc

After it, newsroom_cdc_hourly has no runs and catches up from its start_date: the first run takes a
new snapshot of newsroom. A clean start is *Init OLTP*, then *Init lakehouse*. No retries: a half
reset is fixed by running the DAG again, every step can repeat.
"""

from datetime import UTC, datetime

from airflow.sdk import dag, task


def _reset() -> object:
    """Returns the reset of the real pipeline, built from the environment of the Airflow container."""
    import os

    from news.lake_reset import LakehouseReset

    return LakehouseReset.from_env(os.environ)


@dag(
    dag_id="lakehouse_init",
    schedule=None,
    start_date=datetime(2026, 11, 29, tzinfo=UTC),
    catchup=False,
    max_active_runs=1,
    default_args={"retries": 0},
    tags=["lakehouse", "reset"],
    doc_md=__doc__,
)
def lakehouse_init() -> None:
    """Builds the DAG: pause_cdc >> reset_scheduler >> reset_slot >> purge_lake >> resume_cdc."""

    @task
    def pause_cdc() -> dict:
        """Pauses newsroom_cdc_hourly and waits for its running run."""
        return _reset().pause_cdc()

    @task
    def reset_scheduler() -> dict:
        """Deletes every run of newsroom_cdc_hourly."""
        return _reset().reset_scheduler()

    @task
    def reset_slot() -> dict:
        """Drops and creates the slot lake_cdc."""
        return _reset().reset_slot()

    @task
    def purge_lake() -> dict:
        """Deletes raw/newsroom, staging, clean and features in the bucket lake."""
        return _reset().purge_lake()

    @task
    def resume_cdc() -> dict:
        """Unpauses newsroom_cdc_hourly."""
        return _reset().resume_cdc()

    pause_cdc() >> reset_scheduler() >> reset_slot() >> purge_lake() >> resume_cdc()


lakehouse_init()
