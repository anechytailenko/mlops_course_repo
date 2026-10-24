"""Unit tests of news.airflow_client against a fake Airflow: no server, no network."""

import json
from urllib.request import Request

import pytest

from news.airflow_client import AirflowClient, AirflowError, DagRun


class FakeAirflow:
    """Answers requests from a table keyed by "METHOD path" and records what it was sent."""

    def __init__(self, answers: dict[str, list[tuple[int, dict]]]) -> None:
        """Takes the answers; a key with several answers gives them in order."""
        self.answers = answers
        self.sent: list[tuple[str, str, dict | None, str]] = []

    def __call__(self, request: Request) -> tuple[int, bytes]:
        """Records the request and returns the next answer for its key."""
        path = request.full_url.removeprefix("http://airflow")
        body = json.loads(request.data) if request.data else None
        self.sent.append((request.get_method(), path, body, request.get_header("Authorization") or ""))
        status, answer = self.answers[f"{request.get_method()} {path}"].pop(0)
        return status, json.dumps(answer).encode()


def test_login_then_calls_carry_the_token() -> None:
    """The password goes only to /auth/token; later calls send the bearer token instead."""
    fake = FakeAirflow({
        "POST /auth/token": [(201, {"access_token": "tok"})],
        "GET /api/v2/importErrors": [(200, {"total_entries": 0})],
    })
    client = AirflowClient("http://airflow/", send=fake)
    client.login("admin", "secret")
    assert client.import_errors() == 0
    assert fake.sent[0][3] == "" and fake.sent[1][3] == "Bearer tok"
    assert "secret" not in json.dumps(fake.sent[1])


def test_wait_polls_until_the_run_finishes() -> None:
    """queued → running → success: three polls, two sleeps."""
    run = DagRun("hello", "r1", "queued")
    fake = FakeAirflow({"GET /api/v2/dags/hello/dagRuns/r1": [(200, {"state": s}) for s in ("queued", "running", "success")]})
    sleeps: list[float] = []
    assert AirflowClient("http://airflow", send=fake, sleep=sleeps.append).wait(run).state == "success"
    assert sleeps == [2.0, 2.0]


def test_wait_gives_up_after_the_timeout() -> None:
    """A run that never finishes raises TimeoutError instead of hanging."""
    fake = FakeAirflow({"GET /api/v2/dags/hello/dagRuns/r1": [(200, {"state": "running"})] * 3})
    with pytest.raises(TimeoutError):
        AirflowClient("http://airflow", send=fake, sleep=lambda _: None).wait(DagRun("hello", "r1", "queued"), timeout=4)


def test_trigger_sends_no_logical_date() -> None:
    """A manual run asks for logical_date null (Airflow 3: no data interval) and returns its id."""
    fake = FakeAirflow({"POST /api/v2/dags/hello/dagRuns": [(200, {"dag_run_id": "manual__1", "state": "queued"})]})
    run = AirflowClient("http://airflow", send=fake).trigger("hello")
    assert run == DagRun("hello", "manual__1", "queued")
    assert fake.sent[0][2] == {"logical_date": None, "conf": {}}


def test_errors_carry_status_and_detail() -> None:
    """A 401 becomes AirflowError with status 401 and the detail of the answer."""
    fake = FakeAirflow({"POST /auth/token": [(401, {"detail": "Invalid credentials"})]})
    with pytest.raises(AirflowError, match="Invalid credentials") as error:
        AirflowClient("http://airflow", send=fake).login("admin", "wrong")
    assert error.value.status == 401


def test_trigger_for_a_logical_date_sends_it() -> None:
    """A run for a given hour sends that logical date; the timetable makes it the data interval."""
    from datetime import UTC, datetime

    fake = FakeAirflow({"POST /api/v2/dags/cdc/dagRuns": [(200, {"dag_run_id": "manual__2026", "state": "queued"})]})
    AirflowClient("http://airflow", send=fake).trigger("cdc", logical_date=datetime(2026, 11, 29, 14, tzinfo=UTC))
    assert fake.sent[0][2]["logical_date"] == "2026-11-29T14:00:00+00:00"


def test_runs_lists_the_newest_first() -> None:
    """runs asks for the latest runs ordered by logical date, newest first."""
    path = "/api/v2/dags/cdc/dagRuns?order_by=-logical_date&limit=2"
    fake = FakeAirflow({f"GET {path}": [(200, {"dag_runs": [{"dag_run_id": "b", "state": "success"}, {"dag_run_id": "a", "state": "failed"}]})]})
    assert [r.state for r in AirflowClient("http://airflow", send=fake).runs("cdc", limit=2)] == ["success", "failed"]


def test_all_runs_follows_the_pages_and_filters_by_state() -> None:
    """Two pages of one run each; the state filter is part of the query."""
    base = "GET /api/v2/dags/d/dagRuns?order_by=id&limit=1&offset="
    fake = FakeAirflow({
        base + "0&state=running": [(200, {"dag_runs": [{"dag_run_id": "a", "state": "running"}], "total_entries": 2})],
        base + "1&state=running": [(200, {"dag_runs": [{"dag_run_id": "b", "state": "running"}], "total_entries": 2})],
    })
    found = AirflowClient("http://airflow", send=fake).all_runs("d", ("running",), page=1)
    assert [r.run_id for r in found] == ["a", "b"]


def test_pause_and_delete_run() -> None:
    """pause sends is_paused true; delete_run quotes the run id (it holds + and :)."""
    fake = FakeAirflow({
        "PATCH /api/v2/dags/d": [(200, {})],
        "DELETE /api/v2/dags/d/dagRuns/scheduled__2026-11-30T11%3A00%3A00%2B00%3A00": [(204, {})],
    })
    client = AirflowClient("http://airflow", send=fake)
    client.pause("d")
    client.delete_run("d", "scheduled__2026-11-30T11:00:00+00:00")
    assert fake.sent[0][2] == {"is_paused": True}
