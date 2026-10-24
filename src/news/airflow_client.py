"""Client of the Airflow 3 REST API (design 6.3): log in, pause and unpause a DAG, trigger it, wait for
the run, list and delete runs.

Used by the integration tests, make cdc-gate-demo and the DAG lakehouse_init (plan 5.9), which pauses
newsroom_cdc_hourly and deletes its runs. Standard library only; the HTTP call is injected so unit tests need no server.
"""

import json
import time
from collections.abc import Callable
from dataclasses import dataclass
from datetime import datetime
from typing import Any
from urllib.error import HTTPError
from urllib.parse import quote
from urllib.request import Request, urlopen

Send = Callable[[Request], tuple[int, bytes]]

FINISHED = frozenset({"success", "failed"})


class AirflowError(RuntimeError):
    """An Airflow API call answered with an HTTP error; carries the status."""

    def __init__(self, status: int, method: str, path: str, detail: str) -> None:
        """Takes the status, the request and the problem detail of the answer."""
        super().__init__(f"Airflow {method} {path}: {status} {detail}")
        self.status = status


def urllib_send(request: Request, timeout: float = 10.0) -> tuple[int, bytes]:
    """Sends request with urllib and returns the status and body, also for 4xx and 5xx answers."""
    try:
        with urlopen(request, timeout=timeout) as response:
            return response.status, response.read()
    except HTTPError as error:
        return error.code, error.read()


@dataclass(frozen=True)
class DagRun:
    """One run of a DAG as the API reports it."""

    dag_id: str
    run_id: str
    state: str


class AirflowClient:
    """Airflow REST API v2 with a bearer token from POST /auth/token. The password is used once, to
    get the token, and is never stored or logged."""

    def __init__(self, base_url: str, send: Send = urllib_send, sleep: Callable[[float], None] = time.sleep) -> None:
        """Takes the api-server URL (http://localhost:8083), the HTTP call and the sleep of wait."""
        self._base = base_url.rstrip("/")
        self._send = send
        self._sleep = sleep
        self._token = ""

    def login(self, username: str, password: str) -> None:
        """Exchanges the user's password for a token; AirflowError 401 on wrong credentials."""
        answer = self._call("POST", "/auth/token", {"username": username, "password": password}, auth=False)
        self._token = answer["access_token"]

    def import_errors(self) -> int:
        """Returns how many DAG files failed to import."""
        return int(self._call("GET", "/api/v2/importErrors")["total_entries"])

    def unpause(self, dag_id: str) -> None:
        """Unpauses dag_id (new DAGs start paused)."""
        self._call("PATCH", f"/api/v2/dags/{dag_id}", {"is_paused": False})

    def pause(self, dag_id: str) -> None:
        """Pauses dag_id: the scheduler creates no new runs; a running one goes on to its end."""
        self._call("PATCH", f"/api/v2/dags/{dag_id}", {"is_paused": True})

    def trigger(self, dag_id: str, conf: dict[str, Any] | None = None, logical_date: datetime | None = None) -> DagRun:
        """Starts a manual run of dag_id and returns it. Without logical_date the run has no data
        interval (Airflow 3); with one, the DAG's timetable gives the run that interval."""
        when = logical_date.isoformat() if logical_date else None
        answer = self._call("POST", f"/api/v2/dags/{dag_id}/dagRuns", {"logical_date": when, "conf": conf or {}})
        return DagRun(dag_id, answer["dag_run_id"], answer["state"])

    def runs(self, dag_id: str, limit: int = 100) -> list[DagRun]:
        """Returns the latest runs of dag_id, newest logical date first."""
        answer = self._call("GET", f"/api/v2/dags/{dag_id}/dagRuns?order_by=-logical_date&limit={limit}")
        return [DagRun(dag_id, run["dag_run_id"], run["state"]) for run in answer["dag_runs"]]

    def all_runs(self, dag_id: str, states: tuple[str, ...] = (), page: int = 100) -> list[DagRun]:
        """Returns every run of dag_id, page by page, optionally only those in states."""
        filters = "".join(f"&state={state}" for state in states)
        found: list[DagRun] = []
        while True:
            answer = self._call("GET", f"/api/v2/dags/{dag_id}/dagRuns?order_by=id&limit={page}&offset={len(found)}{filters}")
            found += [DagRun(dag_id, run["dag_run_id"], run["state"]) for run in answer["dag_runs"]]
            if not answer["dag_runs"] or len(found) >= answer["total_entries"]:
                return found

    def delete_run(self, dag_id: str, run_id: str) -> None:
        """Deletes one run with its task instances, XComs and log records."""
        self._call("DELETE", f"/api/v2/dags/{dag_id}/dagRuns/{quote(run_id, safe='')}")

    def run(self, dag_id: str, run_id: str) -> DagRun:
        """Returns the current state of one run."""
        answer = self._call("GET", f"/api/v2/dags/{dag_id}/dagRuns/{run_id}")
        return DagRun(dag_id, run_id, answer["state"])

    def wait(self, run: DagRun, timeout: float = 120.0, every: float = 2.0) -> DagRun:
        """Polls run until it succeeds or fails; TimeoutError after timeout seconds."""
        waited = 0.0
        while True:
            current = self.run(run.dag_id, run.run_id)
            if current.state in FINISHED:
                return current
            if waited >= timeout:
                raise TimeoutError(f"{run.dag_id} {run.run_id} still {current.state} after {timeout:.0f} s")
            self._sleep(every)
            waited += every

    def _call(self, method: str, path: str, body: dict[str, Any] | None = None, auth: bool = True) -> dict[str, Any]:
        """Sends one JSON request and returns the decoded answer; AirflowError for a status ≥ 400."""
        headers = {"Content-Type": "application/json", "Accept": "application/json"}
        if auth:
            headers["Authorization"] = f"Bearer {self._token}"
        data = json.dumps(body).encode() if body is not None else None
        status, raw = self._send(Request(self._base + path, data=data, headers=headers, method=method))
        if status >= 400:
            raise AirflowError(status, method, path, _detail(raw))
        return json.loads(raw) if raw else {}


def _detail(raw: bytes) -> str:
    """Returns the detail of an error body, or its first 200 characters."""
    try:
        return str(json.loads(raw).get("detail", ""))[:200]
    except (ValueError, AttributeError):
        return raw.decode(errors="replace")[:200]
