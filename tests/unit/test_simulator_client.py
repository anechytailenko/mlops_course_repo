"""Unit tests of news.simulator_client against a fake newsroom-web: no server, no network."""

import json
from datetime import date
from urllib.request import Request

import pytest

from news.simulator_client import (
    CorpusStatus,
    Job,
    SimulatorBusyError,
    SimulatorClient,
    SimulatorError,
)


class FakeWeb:
    """Answers requests from a table keyed by "METHOD path" and records what it was sent."""

    def __init__(self, answers: dict[str, list[tuple[int, dict]]]) -> None:
        """Takes the answers; a key with several answers gives them in order."""
        self.answers = answers
        self.sent: list[tuple[str, str, dict | None, str]] = []

    def __call__(self, request: Request) -> tuple[int, bytes]:
        """Records the request and returns the next answer for its key."""
        path = request.full_url.removeprefix("http://web")
        body = json.loads(request.data) if request.data else None
        self.sent.append((request.get_method(), path, body, request.get_header("Authorization") or ""))
        status, answer = self.answers[f"{request.get_method()} {path}"].pop(0)
        return status, json.dumps(answer).encode()


def job(state: str, job_id: int = 3, **extra: object) -> dict:
    """Returns a job of kind update-corpus as the simulator reports it."""
    return {"id": job_id, "kind": "update-corpus", "state": state, "counts": {"api_calls": 2}, **extra}


def test_login_start_and_wait_until_the_job_ends() -> None:
    """The password goes only to /auth/login; the job is polled until it is no longer running."""
    fake = FakeWeb({
        "POST /auth/login": [(200, {"access_token": "tok"})],
        "POST /simulator/corpus/update": [(202, job("running"))],
        "GET /simulator/jobs/current": [(200, job("running")), (200, job("succeeded"))],
    })
    sleeps: list[float] = []
    client = SimulatorClient("http://web/", send=fake, sleep=sleeps.append)
    client.login("admin", "s3cret")
    done = client.wait(client.update_corpus())
    assert done.state == "succeeded" and done.counts == {"api_calls": 2} and sleeps == [5.0]
    assert fake.sent[0][2] == {"user_id": "admin", "password": "s3cret"} and fake.sent[1][3] == "Bearer tok"
    assert all("s3cret" not in json.dumps(sent) for sent in fake.sent[1:])


def test_replay_runs_sync_then_publish_with_the_token() -> None:
    """Sync OLTP and Publish all are started with the admin's token and followed like any job."""
    fake = FakeWeb({
        "POST /auth/login": [(200, {"access_token": "tok"})],
        "POST /simulator/oltp/sync": [(202, job("running", 5, kind="sync-oltp"))],
        "POST /simulator/publish-all": [(202, job("running", 6, kind="publish-all"))],
        "GET /simulator/jobs/current": [(200, job("succeeded", 5)), (200, job("succeeded", 6))],
    })
    client = SimulatorClient("http://web", send=fake, sleep=lambda _: None)
    client.login("admin", "pw")
    states = [client.wait(start()).state for start in (client.sync_oltp, client.publish_all)]
    assert states == ["succeeded", "succeeded"]
    assert [(m, p, a) for m, p, _, a in fake.sent if m == "POST" and p != "/auth/login"] == [
        ("POST", "/simulator/oltp/sync", "Bearer tok"), ("POST", "/simulator/publish-all", "Bearer tok")]


def test_a_busy_simulator_is_its_own_error() -> None:
    """409 while another job runs becomes SimulatorBusyError, so Airflow retries the task."""
    fake = FakeWeb({"POST /simulator/corpus/update": [(409, {"detail": "a job is running"})]})
    with pytest.raises(SimulatorBusyError):
        SimulatorClient("http://web", send=fake).update_corpus()


def test_a_replaced_job_and_a_timeout_are_errors() -> None:
    """Another job id in jobs/current means ours is not followed; a job that never ends times out."""
    replaced = FakeWeb({"GET /simulator/jobs/current": [(200, job("running", job_id=4))]})
    with pytest.raises(SimulatorError, match="replaced"):
        SimulatorClient("http://web", send=replaced).wait(Job(3, "update-corpus", "running"))
    endless = FakeWeb({"GET /simulator/jobs/current": [(200, job("running"))] * 3})
    with pytest.raises(TimeoutError):
        SimulatorClient("http://web", send=endless, sleep=lambda _: None).wait(Job(3, "update-corpus", "running"), timeout=5, every=5)


def test_status_and_its_problems() -> None:
    """A corpus that ends yesterday without gaps passes; an older end or a missing day does not."""
    fake = FakeWeb({"GET /simulator/status": [(200, {"corpus": {"first_day": "2026-07-01", "last_day": "2026-11-29",
                                                               "days": 152, "missing_days": []}})]})
    status = SimulatorClient("http://web", send=fake).status()
    assert status.problems(date(2026, 11, 29)) == []
    assert status.problems(date(2026, 11, 30)) == ["corpus ends on 2026-11-29, expected 2026-11-30"]
    gaps = CorpusStatus("2026-07-01", "2026-11-29", 151, ("2026-08-15",))
    assert gaps.problems(date(2026, 11, 29)) == ["1 missing days, first 2026-08-15"]

