"""Client of newsroom-simulator for the DAG guardian_corpus_daily (design F10, F11, 5.2; plan 5.10, 5T).

The Guardian corpus is downloaded by the Go simulator only: it holds the API key, writes the raw
partitions and runs DVC. The DAG asks it to do the same as the buttons *Update Guardian data*, then
*Sync OLTP* and *Publish all* (the replay of the new day with Guardian times): log in to
article-service as the admin, start each job, follow it to its end, then read the corpus status.
Standard library only; the HTTP call is injected, as in news.airflow_client.
"""

import json
import time
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import date
from typing import Any
from urllib.request import Request

from news.airflow_client import Send, urllib_send


class SimulatorError(RuntimeError):
    """An answer of article-service or newsroom-simulator with an HTTP error; carries the status."""

    def __init__(self, status: int, method: str, path: str, detail: str) -> None:
        """Takes the status, the request and the problem detail of the answer."""
        super().__init__(f"{method} {path}: {status} {detail}")
        self.status = status


class SimulatorBusyError(SimulatorError):
    """Another job of newsroom-simulator runs (409): the task is retried later."""


@dataclass(frozen=True)
class Job:
    """One job of newsroom-simulator as GET /simulator/jobs/current reports it."""

    id: int
    kind: str
    state: str
    counts: dict[str, int] = field(default_factory=dict)
    error: str = ""

    @classmethod
    def parse(cls, answer: dict[str, Any]) -> "Job":
        """Builds the job from the JSON of the simulator."""
        return cls(answer["id"], answer["kind"], answer["state"], dict(answer.get("counts") or {}), answer.get("error", ""))


@dataclass(frozen=True)
class CorpusStatus:
    """The corpus period from GET /simulator/status."""

    first_day: str
    last_day: str
    days: int
    missing_days: tuple[str, ...]

    def problems(self, target: date) -> list[str]:
        """Returns why the corpus does not reach target without gaps (empty when it does)."""
        found = []
        if not self.last_day or self.last_day < target.isoformat():
            found.append(f"corpus ends on {self.last_day or 'nothing'}, expected {target.isoformat()}")
        if self.missing_days:
            found.append(f"{len(self.missing_days)} missing days, first {self.missing_days[0]}")
        return found


class SimulatorClient:
    """newsroom-simulator through newsroom-web (one origin): /auth/login of article-service, then the
    /simulator/ API with the admin's bearer token. The password is sent only to /auth/login."""

    def __init__(self, base_url: str, send: Send = urllib_send, sleep: Callable[[float], None] = time.sleep) -> None:
        """Takes the URL of newsroom-web (http://newsroom-web:8080), the HTTP call and the sleep of wait."""
        self._base = base_url.rstrip("/")
        self._send = send
        self._sleep = sleep
        self._token = ""

    def login(self, user: str, password: str) -> None:
        """Exchanges the admin's password for a token of article-service."""
        self._token = self._call("POST", "/auth/login", {"user_id": user, "password": password}, auth=False)["access_token"]

    def update_corpus(self) -> Job:
        """Starts the job of Update Guardian data; SimulatorBusyError when another job runs."""
        return Job.parse(self._call("POST", "/simulator/corpus/update"))

    def sync_oltp(self) -> Job:
        """Starts the job of Sync OLTP (a draft for every corpus article the newsroom lacks)."""
        return Job.parse(self._call("POST", "/simulator/oltp/sync"))

    def publish_all(self) -> Job:
        """Starts the job of Publish all (every draft under its Guardian class, at the Guardian time)."""
        return Job.parse(self._call("POST", "/simulator/publish-all"))

    def wait(self, job: Job, timeout: float = 1800.0, every: float = 5.0) -> Job:
        """Polls the current job until job ends; TimeoutError after timeout seconds."""
        waited = 0.0
        while True:
            current = Job.parse(self._call("GET", "/simulator/jobs/current", auth=False))
            if current.id != job.id:
                raise SimulatorError(409, "GET", "/simulator/jobs/current", f"job {job.id} was replaced by job {current.id}")
            if current.state != "running":
                return current
            if waited >= timeout:
                raise TimeoutError(f"job {job.id} ({job.kind}) still running after {timeout:.0f} s")
            self._sleep(every)
            waited += every

    def status(self) -> CorpusStatus:
        """Returns the corpus period from GET /simulator/status."""
        corpus = self._call("GET", "/simulator/status", auth=False)["corpus"]
        return CorpusStatus(corpus.get("first_day", ""), corpus.get("last_day", ""), corpus.get("days", 0),
                            tuple(corpus.get("missing_days") or ()))

    def _call(self, method: str, path: str, body: dict[str, Any] | None = None, auth: bool = True) -> dict[str, Any]:
        """Sends one JSON request and returns the decoded answer; SimulatorError for a status ≥ 400."""
        headers = {"Content-Type": "application/json", "Accept": "application/json"}
        if auth:
            headers["Authorization"] = f"Bearer {self._token}"
        data = json.dumps(body).encode() if body is not None else None
        status, raw = self._send(Request(self._base + path, data=data, headers=headers, method=method))
        if status >= 400:
            error = SimulatorBusyError if status == 409 else SimulatorError
            raise error(status, method, path, _detail(raw))
        return json.loads(raw) if raw else {}


def _detail(raw: bytes) -> str:
    """Returns the detail of an error body, or its first 200 characters."""
    try:
        return str(json.loads(raw).get("detail", ""))[:200]
    except (ValueError, AttributeError):
        return raw.decode(errors="replace")[:200]
