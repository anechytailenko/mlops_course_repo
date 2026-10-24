"""DAG guardian_corpus_daily: the daily download and replay of the Guardian corpus (design F10, F11,
5.2; plan 5.10, 5T).

A thin wrapper over newsroom-simulator, which alone holds the Guardian key, writes the partitions
data/external/guardian/date=D and runs dvc add + push. Every day at 01:00 UTC, once day D is over:

    update_corpus: the job of the button *Update Guardian data* (every missing day up to yesterday,
                   _corpus.json, DVC), followed to its end; its counts go to the log
    check_corpus:  the corpus reaches day D (the day before the run) without gaps
    replay_day:    Sync OLTP, then Publish all: the new day becomes drafts and publications of
                   newsroom at Guardian time (created firstPublicationDate − 1 h, published at it),
                   so the newsroom timeline reaches yesterday; newsroom_cdc_hourly picks the changes
                   up in its next hour and places them on day D (late data, design 5.2 "Two clocks")

catchup is off: one run fills every missing day, so runs for past days would only repeat it. A run
that finds the corpus complete costs no API call. A busy simulator (another job) is retried; a used
up daily quota fails the run, and the next day goes on. The changed data/external/guardian.dvc is
committed to git by a person (design 6.2, Assumption).
"""

from datetime import UTC, datetime, timedelta

from airflow.sdk import dag, get_current_context, task


def _client() -> object:
    """Returns the simulator client, logged in as the admin of article-service."""
    import os

    from news.simulator_client import SimulatorClient

    client = SimulatorClient(os.environ.get("NEWSROOM_WEB_URL", "http://newsroom-web:8080"))
    client.login(os.environ.get("ADMIN_USER", "admin"), os.environ["ADMIN_PASSWORD"])
    return client


@dag(
    dag_id="guardian_corpus_daily",
    schedule="0 1 * * *",
    start_date=datetime(2026, 11, 30, tzinfo=UTC),
    catchup=False,
    max_active_runs=1,
    default_args={"retries": 3, "retry_delay": timedelta(minutes=5)},
    tags=["corpus", "guardian", "dvc"],
    doc_md=__doc__,
)
def guardian_corpus_daily() -> None:
    """Builds the DAG: update_corpus >> check_corpus >> replay_day."""

    @task
    def update_corpus() -> dict:
        """Runs Update Guardian data in newsroom-simulator and fails when the job failed."""
        from airflow.sdk.exceptions import AirflowFailException

        client = _client()
        job = client.wait(client.update_corpus())
        print({"job": job.id, "state": job.state, "counts": job.counts, "error": job.error})
        if job.state != "succeeded":
            raise AirflowFailException(f"update-corpus job {job.id} {job.state}: {job.error}")
        return {"job": job.id, "counts": job.counts}

    @task
    def check_corpus() -> dict:
        """Checks that the corpus reaches the day before the run without missing days."""
        from airflow.sdk.exceptions import AirflowFailException

        target = (get_current_context()["dag_run"].run_after.astimezone(UTC) - timedelta(days=1)).date()
        status = _client().status()
        report = {"target": target.isoformat(), "first_day": status.first_day, "last_day": status.last_day,
                  "days": status.days, "missing_days": len(status.missing_days)}
        print(report)
        if problems := status.problems(target):
            raise AirflowFailException("; ".join(problems))
        return report

    @task
    def replay_day() -> dict:
        """Runs Sync OLTP and then Publish all in newsroom-simulator; fails when a job failed."""
        from airflow.sdk.exceptions import AirflowFailException

        client = _client()
        report = {}
        for name, start in (("sync_oltp", client.sync_oltp), ("publish_all", client.publish_all)):
            job = client.wait(start())
            print({"step": name, "job": job.id, "state": job.state, "counts": job.counts, "error": job.error})
            if job.state != "succeeded":
                raise AirflowFailException(f"{name} job {job.id} {job.state}: {job.error}")
            report[name] = job.counts
        return report

    update_corpus() >> check_corpus() >> replay_day()


guardian_corpus_daily()
