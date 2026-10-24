"""Unit tests of news.lake_reset: the five steps of lakehouse_init on fakes of Airflow, the slot and
the bucket."""

import pytest
from cdc_fakes import MemoryStore

from news.airflow_client import DagRun
from news.lake_reset import CDC_DAG, LakehouseReset


class FakeAirflow:
    """Airflow with runs of one DAG: pause, unpause, list by state, delete; a running run finishes
    after finish_after polls."""

    def __init__(self, runs: list[DagRun], finish_after: int = 0) -> None:
        """Takes the runs and after how many polls a running run becomes success."""
        self.runs = list(runs)
        self.finish_after = finish_after
        self.calls: list[str] = []

    def pause(self, dag_id: str) -> None:
        """Records the pause."""
        self.calls.append(f"pause {dag_id}")

    def unpause(self, dag_id: str) -> None:
        """Records the unpause."""
        self.calls.append(f"unpause {dag_id}")

    def all_runs(self, dag_id: str, states: tuple[str, ...] = ()) -> list[DagRun]:
        """Returns the runs in states (all without states); every poll brings a running run closer
        to its end."""
        if states == ("running",):
            if self.finish_after == 0:
                self.runs = [DagRun(r.dag_id, r.run_id, "success" if r.state == "running" else r.state) for r in self.runs]
            self.finish_after -= 1
        return [r for r in self.runs if not states or r.state in states]

    def delete_run(self, dag_id: str, run_id: str) -> None:
        """Removes the run."""
        self.calls.append(f"delete {run_id}")
        self.runs = [r for r in self.runs if r.run_id != run_id]


class FakeSlot:
    """A slot that exists or not."""

    name = "lake_cdc"

    def __init__(self, exists: bool) -> None:
        """Takes whether the slot exists."""
        self.exists = exists
        self.calls: list[str] = []

    def drop(self) -> bool:
        """Drops the slot; returns whether it existed."""
        existed, self.exists = self.exists, False
        self.calls.append("drop")
        return existed

    def create(self) -> bool:
        """Creates the slot."""
        created, self.exists = not self.exists, True
        self.calls.append("create")
        return created


def runs(*states: str) -> list[DagRun]:
    """Returns runs of the CDC DAG with the given states."""
    return [DagRun(CDC_DAG, f"scheduled__{n}", state) for n, state in enumerate(states)]


def reset(airflow: FakeAirflow, slot: FakeSlot | None = None, store: MemoryStore | None = None, timeout: float = 900.0) -> LakehouseReset:
    """Returns the reset over fakes, waiting without sleeping."""
    return LakehouseReset(airflow, slot or FakeSlot(True), store or MemoryStore(), sleep=lambda _: None, timeout=timeout)


def test_pause_waits_for_the_running_run() -> None:
    """The DAG is paused first; a running run is polled until it ends (two waits of 5 s)."""
    airflow = FakeAirflow(runs("success", "running"), finish_after=2)
    assert reset(airflow).pause_cdc() == {"paused": CDC_DAG, "waited_s": 10.0}
    assert airflow.calls == [f"pause {CDC_DAG}"]


def test_pause_gives_up_after_the_timeout() -> None:
    """A run that never ends fails the step instead of hanging."""
    with pytest.raises(TimeoutError):
        reset(FakeAirflow(runs("running"), finish_after=100), timeout=10).pause_cdc()


def test_reset_scheduler_deletes_every_run() -> None:
    """Success, failed and queued runs are all deleted."""
    airflow = FakeAirflow(runs("success", "failed", "queued"))
    assert reset(airflow).reset_scheduler() == {"deleted_runs": 3}
    assert airflow.runs == []


def test_reset_slot_drops_and_creates() -> None:
    """An existing slot is dropped and created again; a missing one is just created."""
    slot = FakeSlot(True)
    assert reset(FakeAirflow([]), slot).reset_slot() == {"slot": "lake_cdc", "dropped": True, "created": True}
    assert slot.calls == ["drop", "create"] and slot.exists
    assert reset(FakeAirflow([]), FakeSlot(False)).reset_slot()["dropped"] is False


def test_purge_deletes_the_layers_and_keeps_the_demo_batch() -> None:
    """raw/newsroom, staging, clean and features go; raw/_demo_bad stays."""
    store = MemoryStore()
    for key in ("raw/newsroom/articles/hour=1/changes.parquet", "raw/newsroom/_manifests/hour=1.json", "staging/x",
                "clean/articles/_delta_log/0.json", "features/author_stats/p.parquet", "raw/_demo_bad/x"):
        store.put(key, b"x", "application/octet-stream")
    assert reset(FakeAirflow([]), store=store).purge_lake() == {
        "raw/newsroom/": 2, "staging/": 1, "clean/": 1, "features/": 1}
    assert list(store.objects) == ["raw/_demo_bad/x"]


def test_resume_unpauses() -> None:
    """The last step unpauses the CDC DAG."""
    airflow = FakeAirflow([])
    assert reset(airflow).resume_cdc() == {"unpaused": CDC_DAG}
    assert airflow.calls == [f"unpause {CDC_DAG}"]
