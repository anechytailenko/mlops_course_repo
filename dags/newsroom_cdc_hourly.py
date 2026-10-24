"""DAG newsroom_cdc_hourly: CDC from the WAL of newsroom into the lakehouse (design 5.2; plan 5.4–5.8).

Every UTC hour [data_interval_start, data_interval_end) the task extract peeks the slot lake_cdc,
decodes pgoutput and writes the changes committed before the interval end to
lake/raw/newsroom/<table>/hour=…/changes.parquet, once per hour; only then is the slot advanced.
A rerun of an hour that is in raw reads nothing. validate is the quality gate on the hour's raw
rows (news.cdc.validate: schema, the contract with newsroom; continuity, no change lost by
lock_version): more than 5% bad rows fails the task without a retry, and nothing reaches clean.
transform types the hour's articles changes into versions and stages them; load overwrites the
hour's partition of the Delta table clean.articles (and, on the first run, the snapshot
partition). build_features recomputes the partitions of features.author_stats that the hour's
new labels touch (late data: a replayed day arrives a day late), the missing ones and, in the run
ending at 00:00 UTC, the new day D+1 (news.features.author_stats). quality_check checks the
result (news.quality): raw and clean hold the same versions, the slot lag is under 256 MB, and
every author_stats partition written covers every active author; it reports freshness. A failed check fails the run without a retry.

A manual run with conf {"demo_prefix": ..., "demo_hour": "YYYY-MM-DDTHH"} (make cdc-gate-demo)
skips extract and validates that batch instead: the evidence that the gate can fail.

CronDataIntervalTimetable gives every run a real one-hour interval (Airflow 3 cron schedules
alone give start = end). catchup with one active run means every hour gets its own run, in order.
"""

import os
from datetime import UTC, datetime, timedelta

from airflow.sdk import dag, get_current_context, task
from airflow.timetables.interval import CronDataIntervalTimetable


@dag(
    dag_id="newsroom_cdc_hourly",
    schedule=CronDataIntervalTimetable("@hourly", timezone="UTC"),
    start_date=datetime(2026, 11, 29, tzinfo=UTC),
    catchup=True,
    max_active_runs=1,
    default_args={"retries": 1, "retry_delay": timedelta(minutes=2)},
    tags=["cdc", "lakehouse"],
    doc_md=__doc__,
)
def newsroom_cdc_hourly() -> None:
    """Builds the DAG: extract >> validate >> transform >> load >> build_features >> quality_check."""

    @task
    def extract() -> dict:
        """Runs news.cdc.extract for the run's data interval and returns its report."""
        from news.cdc.extract import CdcExtractor

        context = get_current_context()
        if "demo_prefix" in (context["dag_run"].conf or {}):
            return {"skipped": "demo run: the slot is not read"}
        report = CdcExtractor.from_env(os.environ).run(context["data_interval_start"], context["data_interval_end"])
        print(report.summary())
        return report.summary()

    @task
    def validate() -> dict:
        """Runs the quality gate on the run's hour in raw; a failed gate fails the task at once."""
        from airflow.sdk.exceptions import AirflowFailException

        from news.cdc.raw import RAW_PREFIX
        from news.cdc.validate import QualityGateError, validate_from_env

        context = get_current_context()
        conf = context["dag_run"].conf or {}
        hour = datetime.strptime(conf["demo_hour"], "%Y-%m-%dT%H").replace(tzinfo=UTC) if "demo_hour" in conf else context["data_interval_start"]
        try:
            report = validate_from_env(hour, conf.get("demo_prefix", RAW_PREFIX), os.environ)
        except QualityGateError as error:
            print(error.report.summary())
            raise AirflowFailException(str(error)) from error
        print(report.summary())
        return report.summary()

    @task
    def transform() -> dict:
        """Stages the typed versions of the run's hour (skipped in a demo run of the gate)."""
        from news.cdc.transform import CleanArticlesJob

        context = get_current_context()
        if "demo_prefix" in (context["dag_run"].conf or {}):
            return {"skipped": "demo run"}
        report = CleanArticlesJob.from_env(os.environ).transform(context["data_interval_start"])
        print(report.summary())
        return report.summary()

    @task
    def load() -> dict:
        """Overwrites the staged partitions of clean.articles (skipped in a demo run of the gate)."""
        from news.cdc.transform import CleanArticlesJob

        context = get_current_context()
        if "demo_prefix" in (context["dag_run"].conf or {}):
            return {"skipped": "demo run"}
        report = CleanArticlesJob.from_env(os.environ).load(context["data_interval_start"])
        print(report.summary())
        return report.summary()

    @task
    def build_features() -> dict:
        """Recomputes the partitions of features.author_stats that the hour's labels touch."""
        from news.features.author_stats import AuthorStatsBuilder

        context = get_current_context()
        if "demo_prefix" in (context["dag_run"].conf or {}):
            return {"skipped": "demo run"}
        report = AuthorStatsBuilder.from_env(os.environ).for_interval(context["data_interval_start"], context["data_interval_end"])
        print(report)
        return report

    @task
    def quality_check() -> dict:
        """Checks the written tables of the run's interval; a failed check fails the task at once."""
        from airflow.sdk.exceptions import AirflowFailException

        from news.quality import QualityCheck, QualityCheckError

        context = get_current_context()
        if "demo_prefix" in (context["dag_run"].conf or {}):
            return {"skipped": "demo run"}
        try:
            written = context["ti"].xcom_pull(task_ids="build_features") or {}
            report = QualityCheck.from_env(os.environ).run(context["data_interval_start"], context["data_interval_end"],
                                                           written.get("event_dates"))
        except QualityCheckError as error:
            print(error.report.summary())
            raise AirflowFailException(str(error)) from error
        print(report.summary())
        return report.summary()

    extract() >> validate() >> transform() >> load() >> build_features() >> quality_check()


newsroom_cdc_hourly()
