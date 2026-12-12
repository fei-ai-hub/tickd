#!/usr/bin/env python3
"""End-to-end smoke test for a running tickd instance.

Usage:
    TICKD_BASE_URL=http://127.0.0.1:8080 \
    TICKD_ADMIN_KEY='...' \
    python3 scripts/e2e_test.py
"""

from __future__ import annotations

import json
import os
import sys
import time
import urllib.error
import urllib.request

BASE = os.environ.get("TICKD_BASE_URL", "http://127.0.0.1:8080").rstrip("/")
KEY = os.environ.get("TICKD_ADMIN_KEY", "")
TIMEOUT = 30


def request(method: str, path: str, body: dict | None = None, key: str | None = KEY):
    data = None
    headers = {"Content-Type": "application/json"}
    if key:
        headers["X-API-Key"] = key
    if body is not None:
        data = json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
            if not raw:
                return resp.status, None
            try:
                return resp.status, json.loads(raw)
            except json.JSONDecodeError:
                return resp.status, raw.decode(errors="replace")
    except urllib.error.HTTPError as exc:
        raw = exc.read()
        try:
            payload = json.loads(raw) if raw else None
        except json.JSONDecodeError:
            payload = raw.decode(errors="replace")
        return exc.code, payload


def wait_run(run_id: str, want: set[str], timeout: float = TIMEOUT) -> dict:
    deadline = time.time() + timeout
    while time.time() < deadline:
        status, run = request("GET", f"/api/v1/runs/{run_id}")
        if status != 200:
            raise AssertionError(f"get run failed: {status} {run}")
        if run["status"] in want:
            return run
        time.sleep(0.2)
    raise AssertionError(f"run {run_id} did not reach {want}")


def create_task(name: str, command: str, **kwargs) -> dict:
    payload = {
        "name": name,
        "type": "shell",
        "schedule": {"kind": "interval", "interval_seconds": 3600},
        "config": {"command": command},
        "timeout_seconds": 10,
    }
    payload.update(kwargs)
    status, task = request("POST", "/api/v1/tasks", payload)
    assert status == 201, f"create task {name}: {status} {task}"
    return task


def main() -> int:
    if not KEY:
        print("TICKD_ADMIN_KEY is required", file=sys.stderr)
        return 2

    status, body = request("GET", "/healthz", key=None)
    assert status == 200 and body["status"] == "ok", (status, body)
    status, body = request("GET", "/readyz", key=None)
    assert status == 200 and body["status"] == "ready", (status, body)

    status, _ = request("GET", "/api/v1/tasks", key="wrong")
    assert status == 401, status

    created = []
    try:
        task = create_task(f"e2e-ok-{int(time.time())}", "echo tickd-e2e-ok")
        created.append(task["id"])
        status, trigger = request("POST", f"/api/v1/tasks/{task['id']}/run")
        assert status == 202, (status, trigger)
        run = wait_run(trigger["run_id"], {"succeeded", "failed", "timed_out"})
        assert run["status"] == "succeeded", run

        status, log = request("GET", f"/api/v1/runs/{trigger['run_id']}/log?tail_lines=50")
        if status != 200 or "tickd-e2e-ok" not in log:
            raise AssertionError(f"log check failed: {status} {log!r}")

        failing = create_task(f"e2e-fail-{int(time.time())}", "exit 7", max_attempts=1)
        created.append(failing["id"])
        status, trigger = request("POST", f"/api/v1/tasks/{failing['id']}/run")
        assert status == 202, (status, trigger)
        run = wait_run(trigger["run_id"], {"failed", "timed_out", "succeeded"})
        assert run["status"] == "failed" and run.get("exit_code") == 7, run

        status, page = request("GET", f"/api/v1/runs?task_id={task['id']}")
        assert status == 200 and page["total"] >= 1, (status, page)

        print("e2e ok")
        return 0
    finally:
        for task_id in created:
            request("DELETE", f"/api/v1/tasks/{task_id}")


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except AssertionError as exc:
        print(f"e2e failed: {exc}", file=sys.stderr)
        raise SystemExit(1)
