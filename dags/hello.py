"""DAG hello: the smoke test of the Airflow stack (lab-2 plan, step 5.1).

One task that logs the data interval of its run. It has no schedule and runs only when triggered,
so a green run proves that the scheduler, the dag-processor, the LocalExecutor and the execution
API of the api-server work together before any pipeline DAG (design 6.3) is added.
"""

from datetime import datetime

from airflow.sdk import dag, get_current_context, task


@dag(
    dag_id="hello",
    schedule=None,
    start_date=datetime(2026, 11, 1),
    catchup=False,
    tags=["smoke"],
    doc_md=__doc__,
)
def hello() -> None:
    """Builds the DAG: one task, say_hello."""

    @task
    def say_hello() -> str:
        """Logs and returns the run id and the data interval the run was given."""
        context = get_current_context()
        line = f"hello from {context['run_id']}: {context.get('data_interval_start')} → {context.get('data_interval_end')}"
        print(line)
        return line

    say_hello()


hello()
