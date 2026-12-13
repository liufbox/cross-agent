#!/usr/bin/env python3
"""Stockflow @qa acceptance: concurrency and restart recovery.

Takes the absolute path of the Stockflow program as its single CLI argument.
It starts the program on a random loopback port against a private temp
database, only stops the child processes it spawned, and never touches any
real database or user configuration.

Coverage (per Stockflow.md @qa role):
  * basic lifecycle: 10 stock in, 4 reserve, cancel, then ship
  * same-key/idempotent replay dedup
  * same-key concurrent replay (single effective create)
  * concurrent grab / oversell prevention (20 race for 7 -> exactly 7)
  * process kill then reopen: state + events recovered, dedup survives restart

Exit status: non-zero on any failed assertion; on success it prints a summary.
"""

import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor

STARTUP_TIMEOUT_SEC = 25.0
HEALTH_POLL_LIMIT = 80


def parse_json(raw):
    try:
        return json.loads(raw)
    except (ValueError, TypeError):
        return None


class Client:
    """Minimal JSON HTTP client built on urllib (stdlib only)."""

    def __init__(self, base):
        self.base = base.rstrip("/")

    def request(self, method, path, body=None):
        url = self.base + path
        data = None
        headers = {"Accept": "application/json"}
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=10) as resp:
                raw = resp.read().decode("utf-8", "replace")
                return resp.status, parse_json(raw)
        except urllib.error.HTTPError as http_error:
            raw = http_error.read().decode("utf-8", "replace")
            return http_error.code, parse_json(raw)
        except Exception:  # noqa: BLE001 - surface transport failures as status 0
            return 0, None


def drain_stream(stream):
    for _ in stream:
        pass


def start_program(prog_path, db_path):
    proc = subprocess.Popen(
        [prog_path, "--addr", "127.0.0.1:0", "--db", db_path],
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        text=True,
    )
    holder = {}

    def read_first_line():
        holder["line"] = proc.stdout.readline()

    reader_thread = threading.Thread(target=read_first_line, daemon=True)
    reader_thread.start()
    reader_thread.join(STARTUP_TIMEOUT_SEC)

    startup_line = (holder.get("line") or "").strip()
    if not startup_line.startswith("http://127.0.0.1:"):
        stop_program(proc)
        raise RuntimeError(f"bad startup line: {startup_line!r}")

    # Keep draining remaining stdout so the child never blocks on a full pipe.
    threading.Thread(target=drain_stream, args=(proc.stdout,), daemon=True).start()

    client = Client(startup_line)
    for _ in range(HEALTH_POLL_LIMIT):
        status, body = client.request("GET", "/health")
        if status == 200 and isinstance(body, dict) and body.get("ok") is True:
            return proc, client
        time.sleep(0.1)
    stop_program(proc)
    raise RuntimeError("program never became healthy")


def stop_program(proc):
    try:
        proc.terminate()
        try:
            proc.wait(timeout=6)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=6)
    except Exception:  # noqa: BLE001 - best-effort teardown of our own child
        pass


class Checker:
    def __init__(self):
        self.results = []  # (name, passed, detail)

    def check(self, name, passed, detail=""):
        self.results.append((name, bool(passed), str(detail)))

    @property
    def failures(self):
        return [row for row in self.results if not row[1]]


def get_stock(client, sku):
    status, body = client.request("GET", "/stock/" + sku)
    if status != 200 or not isinstance(body, dict):
        return None
    return body


def events_count(client):
    status, body = client.request("GET", "/events")
    if status != 200 or not isinstance(body, dict):
        return None
    return body.get("count")


def fire_concurrent(client, method, path, body, n_requests, barrier):
    def worker(_index):
        barrier.wait()
        return client.request(method, path, body)

    with ThreadPoolExecutor(max_workers=n_requests) as pool:
        return list(pool.map(worker, range(n_requests)))


def run_tests(client, checker):
    # ---- 1. basic lifecycle: 10 in, 4 reserve, cancel, then ship ----
    status, _body = client.request(
        "POST", "/stock", {"key": "qa-s-A", "sku": "A", "qty": 10}
    )
    checker.check("stock/A add returns 200", status == 200, f"status={status}")
    stock_after_add = get_stock(client, "A") or {}
    checker.check(
        "stock/A on_hand=10 after add",
        stock_after_add.get("on_hand") == 10 and stock_after_add.get("reserved") == 0,
        stock_after_add,
    )

    client.request("POST", "/orders", {"key": "qa-r-A1", "id": "QA-O1", "sku": "A", "qty": 4})
    stock_after_reserve = get_stock(client, "A") or {}
    checker.check(
        "stock/A reserved=4 available=6 after reserve",
        stock_after_reserve.get("reserved") == 4
        and stock_after_reserve.get("available") == 6,
        stock_after_reserve,
    )

    cancel_status, cancel_body = client.request(
        "POST", "/orders/QA-O1/cancel", {"key": "qa-c-A1"}
    )
    checker.check(
        "cancel QA-O1 returns 200 cancelled",
        cancel_status == 200 and isinstance(cancel_body, dict)
        and cancel_body.get("state") == "cancelled",
        cancel_body,
    )
    stock_after_cancel = get_stock(client, "A") or {}
    checker.check(
        "stock/A reserved=0 available=10 after cancel",
        stock_after_cancel.get("reserved") == 0
        and stock_after_cancel.get("available") == 10,
        stock_after_cancel,
    )

    # ship path uses a fresh reserved order (QA-O2) since QA-O1 is terminal
    client.request("POST", "/orders", {"key": "qa-r-A2", "id": "QA-O2", "sku": "A", "qty": 4})
    ship_status, ship_body = client.request(
        "POST", "/orders/QA-O2/ship", {"key": "qa-h-A2"}
    )
    checker.check(
        "ship QA-O2 returns 200 shipped",
        ship_status == 200 and isinstance(ship_body, dict)
        and ship_body.get("state") == "shipped",
        ship_body,
    )
    stock_after_ship = get_stock(client, "A") or {}
    checker.check(
        "stock/A on_hand=6 reserved=0 after ship",
        stock_after_ship.get("on_hand") == 6 and stock_after_ship.get("reserved") == 0,
        stock_after_ship,
    )

    # ---- 2. idempotent replay dedup (no double add / no double ledger) ----
    events_before_replay = events_count(client)
    replay_stock_status, _replay_stock_body = client.request(
        "POST", "/stock", {"key": "qa-s-A", "sku": "A", "qty": 10}
    )
    replay_order_status, _replay_order_body = client.request(
        "POST", "/orders", {"key": "qa-r-A2", "id": "QA-O2", "sku": "A", "qty": 4}
    )
    events_after_replay = events_count(client)
    stock_after_replay = get_stock(client, "A") or {}
    checker.check(
        "same-key same-semantics replay returns 200",
        replay_stock_status == 200 and replay_order_status == 200,
        f"stock={replay_stock_status} order={replay_order_status}",
    )
    checker.check(
        "replay does not change business data",
        stock_after_replay.get("on_hand") == stock_after_ship.get("on_hand")
        and stock_after_replay.get("reserved") == stock_after_ship.get("reserved"),
        stock_after_replay,
    )
    checker.check(
        "replay does not add events",
        events_before_replay is not None
        and events_before_replay == events_after_replay,
        f"{events_before_replay} -> {events_after_replay}",
    )

    # ---- 3. same-key concurrent replay -> exactly one effective create ----
    client.request("POST", "/stock", {"key": "qa-s-C", "sku": "C", "qty": 5})
    same_key_barrier = threading.Barrier(12)
    same_key_results = fire_concurrent(
        client, "POST", "/orders",
        {"key": "qa-r-C", "id": "QA-CX", "sku": "C", "qty": 2},
        12, same_key_barrier,
    )
    stock_after_same_key = get_stock(client, "C") or {}
    checker.check(
        "same-key concurrent all accepted",
        all(status == 200 for status, _ in same_key_results),
        [status for status, _ in same_key_results],
    )
    checker.check(
        "same-key concurrent reserved=2 (no dup reserve)",
        stock_after_same_key.get("reserved") == 2
        and stock_after_same_key.get("available") == 3,
        stock_after_same_key,
    )

    # ---- 4. concurrent grab / oversell prevention: 20 race for 7 -> 7 win ----
    client.request("POST", "/stock", {"key": "qa-s-D", "sku": "D", "qty": 7})
    race_barrier = threading.Barrier(20)

    def race_worker(index):
        race_barrier.wait()
        return client.request(
            "POST", "/orders",
            {"key": "qa-r-D%d" % index, "id": "QA-D%02d" % index, "sku": "D", "qty": 1},
        )

    with ThreadPoolExecutor(max_workers=20) as pool:
        race_results = list(pool.map(race_worker, range(20)))
    success_count = sum(1 for status, _ in race_results if status == 200)
    conflict_count = sum(1 for status, _ in race_results if status == 409)
    stock_after_race = get_stock(client, "D") or {}
    checker.check(
        "concurrent grab: exactly 7 succeed for 7 units",
        success_count == 7,
        f"success={success_count} conflict={conflict_count}",
    )
    checker.check(
        "concurrent grab: non-winners get 409 (no oversell)",
        conflict_count == 13 and success_count + conflict_count == 20,
        f"success={success_count} conflict={conflict_count}",
    )
    checker.check(
        "stock/D reserved=7 available=0 after race",
        stock_after_race.get("on_hand") == 7
        and stock_after_race.get("reserved") == 7
        and stock_after_race.get("available") == 0,
        stock_after_race,
    )


def snapshot_state(client):
    return {
        "A": get_stock(client, "A"),
        "C": get_stock(client, "C"),
        "D": get_stock(client, "D"),
        "orders/QA-O2": client.request("GET", "/orders/QA-O2")[1],
        "events": events_count(client),
    }


def run_restart_tests(client, checker, before):
    # ---- 5. process kill then reopen: recover + dedup across restart ----
    reopened_stock_a = get_stock(client, "A") or {}
    reopened_stock_d = get_stock(client, "D") or {}
    order_after = client.request("GET", "/orders/QA-O2")[1]
    events_after = events_count(client)

    def json_equal(left, right):
        return json.dumps(left, sort_keys=True) == json.dumps(right, sort_keys=True)

    checker.check(
        "restart recovers stock/A",
        json_equal(before.get("A"), reopened_stock_a),
        f"before={before.get('A')} after={reopened_stock_a}",
    )
    checker.check(
        "restart recovers stock/D (no oversell after recovery)",
        reopened_stock_d.get("on_hand") == 7
        and reopened_stock_d.get("reserved") == 7
        and reopened_stock_d.get("available") == 0,
        reopened_stock_d,
    )
    checker.check(
        "restart recovers order QA-O2 shipped",
        isinstance(order_after, dict) and order_after.get("state") == "shipped",
        order_after,
    )
    checker.check(
        "restart recovers events count",
        before.get("events") == events_after,
        f"before={before.get('events')} after={events_after}",
    )

    # dedup must survive restart: replay an old key, no new event, no state change
    replay_status, _replay_body = client.request(
        "POST", "/stock", {"key": "qa-s-A", "sku": "A", "qty": 10}
    )
    events_after_replay_restart = events_count(client)
    stock_after_replay_restart = get_stock(client, "A") or {}
    checker.check(
        "dedup survives restart (replay 200, no new event)",
        replay_status == 200 and events_after == events_after_replay_restart,
        f"status={replay_status} events {events_after}->{events_after_replay_restart}",
    )
    checker.check(
        "dedup survives restart (stock/A unchanged)",
        json_equal(before.get("A"), stock_after_replay_restart),
        stock_after_replay_restart,
    )


def main(argv):
    if len(argv) != 2:
        print("usage: recovery.py <absolute-path-to-stockflow-program>", file=sys.stderr)
        return 2
    prog_path = os.path.abspath(argv[1])
    if not os.path.isfile(prog_path):
        print(f"program not found: {prog_path}", file=sys.stderr)
        return 2

    temp_dir = tempfile.mkdtemp(prefix="sfqa_")
    db_path = os.path.join(temp_dir, "store.db")
    checker = Checker()
    proc = None
    try:
        proc, client = start_program(prog_path, db_path)
        run_tests(client, checker)
        before_restart = snapshot_state(client)
        stop_program(proc)
        proc = None
        proc, client = start_program(prog_path, db_path)
        run_restart_tests(client, checker, before_restart)
    except Exception as error:  # noqa: BLE001 - top-level harness guard
        checker.check("harness completed without fatal error", False, repr(error))
    finally:
        if proc is not None:
            stop_program(proc)
        shutil.rmtree(temp_dir, ignore_errors=True)

    passed = len(checker.results) - len(checker.failures)
    total = len(checker.results)
    print("recovery.py assertion summary: %d/%d checks passed" % (passed, total))
    for name, ok, detail in checker.results:
        print("  [%s] %s%s" % ("PASS" if ok else "FAIL", name, "" if ok else " :: " + detail))
    if checker.failures:
        print("RESULT: FAIL (%d failing checks)" % len(checker.failures), file=sys.stderr)
        return 1
    print("RESULT: PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
