#!/usr/bin/env python3
"""race.py - DepotFlow v1 black-box race & crash-recovery acceptance suite.

Usage: python -B race.py <depot binary path>
Launches the binary with --addr 127.0.0.1:0 --db <unique temp path>,
reads the actual port from stdout line 1. Covers: oversell race (20
contenders / 7 units), concurrent same-key no double apply, cancel vs
dispatch race, force kill of OUR subprocess only, then reopen the same
DB and verify receipts, in-transit docs, replays, events and conservation.
"""
import http.client
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time

HOST = "127.0.0.1"
CONN_TIMEOUT = 20.0
START_TIMEOUT = 30.0
PORT = None

class Report:
    def __init__(self):
        self.lock = threading.Lock()
        self.checks = 0
        self.failures = []

    def check(self, condition, label, detail="", quiet=False):
        with self.lock:
            self.checks += 1
            if not condition:
                self.failures.append(label + " :: " + detail)
        if not condition:
            print("[FAIL] " + label + " :: " + detail, flush=True)
        elif not quiet:
            print("[ ok ] " + label, flush=True)
        return bool(condition)

    def count(self, label, value):
        print("[num ] " + label + " = " + str(value), flush=True)

    def phase(self, name):
        print("\n===== " + name + " =====", flush=True)

REPORT = Report()

def send_on(conn, method, path, payload=None, raw=None):
    body = raw if raw is not None else (json.dumps(payload) if payload is not None else None)
    headers = {"Content-Type": "application/json"} if body is not None else {}
    conn.request(method, path, body=body, headers=headers)
    resp = conn.getresponse()
    text = resp.read().decode("utf-8", "replace")
    try:
        parsed = json.loads(text)
    except ValueError:
        parsed = None
    return {"status": resp.status, "text": text, "json": parsed}

def http_call(method, path, payload=None, raw=None):
    conn = http.client.HTTPConnection(HOST, PORT, timeout=CONN_TIMEOUT)
    try:
        return send_on(conn, method, path, payload, raw)
    finally:
        conn.close()

def barrier_fire(tasks):
    """tasks: [(method, path, payload)]; all workers open sockets, wait at a
    barrier, then fire simultaneously. Returns (results, errors)."""
    results = [None] * len(tasks)
    errors = [None] * len(tasks)
    barrier = threading.Barrier(len(tasks), timeout=25)
    def worker(index):
        method, path, payload = tasks[index]
        conn = http.client.HTTPConnection(HOST, PORT, timeout=CONN_TIMEOUT)
        try:
            conn.connect()
        except Exception:
            pass
        try:
            barrier.wait()
        except threading.BrokenBarrierError:
            pass
        try:
            results[index] = send_on(conn, method, path, payload)
        except Exception as err:
            errors[index] = repr(err)
        finally:
            try:
                conn.close()
            except Exception:
                pass
    threads = [threading.Thread(target=worker, args=(i,), daemon=True) for i in range(len(tasks))]
    for th in threads:
        th.start()
    for th in threads:
        th.join(timeout=90)
    return results, errors

# ---- state model, driven only by observed first successes ----
STOCK_MODEL = {}        # (src, sku) -> {"on_hand":int,"reserved":int}
TRANSFERS_MODEL = {}    # id -> dict(src,dst,sku,qty,state)
RECEIPTS_PER_SKU = {}   # sku -> cumulative received qty
IN_TRANSIT_PER_SKU = {} # sku -> qty currently in transit
FIRST = {}              # key -> {"method","path","payload","json","kind"}
EVENT_COUNT = 0         # successful state changes applied by this harness

def apply_model(kind, payload, docid=None):
    global EVENT_COUNT
    if kind == "receipt":
        cell = STOCK_MODEL.setdefault((payload["src"], payload["sku"]), {"on_hand": 0, "reserved": 0})
        cell["on_hand"] += payload["qty"]
        RECEIPTS_PER_SKU[payload["sku"]] = RECEIPTS_PER_SKU.get(payload["sku"], 0) + payload["qty"]
    elif kind == "reserve":
        cell = STOCK_MODEL.setdefault((payload["src"], payload["sku"]), {"on_hand": 0, "reserved": 0})
        cell["reserved"] += payload["qty"]
        doc = {"src": payload["src"], "dst": payload["dst"], "sku": payload["sku"],
               "qty": payload["qty"], "state": "reserved"}
        TRANSFERS_MODEL[payload["id"]] = doc
    else:
        doc = TRANSFERS_MODEL[docid]
        qty = doc["qty"]
        if kind == "dispatch":
            src = STOCK_MODEL[(doc["src"], doc["sku"])]
            src["on_hand"] -= qty
            src["reserved"] -= qty
            doc["state"] = "transit"
            IN_TRANSIT_PER_SKU[doc["sku"]] = IN_TRANSIT_PER_SKU.get(doc["sku"], 0) + qty
        elif kind == "receive":
            dst = STOCK_MODEL.setdefault((doc["dst"], doc["sku"]), {"on_hand": 0, "reserved": 0})
            dst["on_hand"] += qty
            doc["state"] = "received"
            IN_TRANSIT_PER_SKU[doc["sku"]] -= qty
        elif kind == "cancel":
            STOCK_MODEL[(doc["src"], doc["sku"])]["reserved"] -= qty
            doc["state"] = "cancelled"
    EVENT_COUNT += 1

def record_first(key, method, path, payload, reply, kind):
    FIRST[key] = {"method": method, "path": path, "payload": payload,
                  "json": reply["json"], "kind": kind}

def do_write(key, method, path, payload, kind, docid=None):
    reply = http_call(method, path, payload)
    ok = REPORT.check(reply["status"] == 200, "setup " + key + " -> 200",
                      "status=" + str(reply["status"]) + " body=" + reply["text"][:160], quiet=True)
    if ok:
        record_first(key, method, path, payload, reply, kind)
        apply_model(kind, payload, docid)
    return reply

def check_stock(src, sku, label, quiet=False):
    cell = STOCK_MODEL.get((src, sku))
    reply = http_call("GET", "/stock/" + src + "/" + sku)
    if cell is None:
        return REPORT.check(reply["status"] == 404, label + " never-received " + src + "/" + sku + " 404",
                            "status=" + str(reply["status"]), quiet=quiet)
    if not REPORT.check(reply["status"] == 200, label + " stock " + src + "/" + sku + " 200",
                        reply["text"][:160], quiet=quiet):
        return False
    stock = reply["json"] or {}
    return REPORT.check(stock.get("on_hand") == cell["on_hand"]
                        and stock.get("reserved") == cell["reserved"]
                        and stock.get("available") == cell["on_hand"] - cell["reserved"],
                        label + " stock " + src + "/" + sku + " matches model",
                        str(stock) + " vs " + str(cell), quiet=quiet)

def check_summary(sku, cumulative_receipts, label, quiet=False):
    reply = http_call("GET", "/summary/" + sku)
    if not REPORT.check(reply["status"] == 200, label + " summary " + sku + " 200",
                        reply["text"][:160], quiet=quiet):
        return
    summary = reply["json"] or {}
    onsum = resum = avsum = 0
    prev_src = None
    sorted_ok = True
    for stock in summary.get("warehouses") or []:
        onsum += stock["on_hand"]; resum += stock["reserved"]; avsum += stock["available"]
        REPORT.check(stock["on_hand"] == stock["available"] + stock["reserved"],
                     label + " " + stock["src"] + " on_hand=available+reserved", str(stock), quiet=True)
        if prev_src is not None and not (prev_src < stock["src"]):
            sorted_ok = False
        prev_src = stock["src"]
    REPORT.check(sorted_ok, label + " warehouses sorted by src", quiet=quiet)
    REPORT.check(summary.get("on_hand") == onsum and summary.get("reserved") == resum
                 and summary.get("available") == avsum,
                 label + " summary totals equal warehouses", str(summary), quiet=quiet)
    REPORT.check(summary.get("total") == (summary.get("on_hand") or 0) + (summary.get("in_transit") or 0),
                 label + " total = on_hand + in_transit", str(summary), quiet=quiet)
    REPORT.check(summary.get("in_transit") == IN_TRANSIT_PER_SKU.get(sku, 0),
                 label + " in_transit matches model", str(summary), quiet=quiet)
    REPORT.check(summary.get("total") == cumulative_receipts,
                 label + " conservation: total == cumulative receipts",
                 "total=" + str(summary.get("total")) + " receipts=" + str(cumulative_receipts), quiet=quiet)

def check_events(label, quiet=True):
    reply = http_call("GET", "/events")
    if not REPORT.check(reply["status"] == 200, label + " events 200", reply["text"][:160], quiet=quiet):
        return
    body = reply["json"] or {}
    REPORT.check(body.get("count") == EVENT_COUNT, label + " events count == successful changes",
                 "count=" + str(body.get("count")) + " expected=" + str(EVENT_COUNT), quiet=quiet)
    events = body.get("events") or []
    REPORT.check(len(events) == min(EVENT_COUNT, 100), label + " events window == min(count,100)",
                 "len=" + str(len(events)), quiet=quiet)
    prev_seq = 0
    seen_keys = set()
    for event in events:
        fields = ("seq", "key", "kind", "id", "src", "dst", "sku", "qty")
        if not all(field in event for field in fields):
            REPORT.check(False, label + " event fields", str(event), quiet=False)
            continue
        REPORT.check(event["seq"] > prev_seq, label + " seq strictly ascending", str(event), quiet=True)
        prev_seq = event["seq"]
        REPORT.check(event["key"] not in seen_keys, label + " unique key per event", str(event), quiet=True)
        seen_keys.add(event["key"])
        REPORT.check(event["kind"] in ("receipt", "reserve", "dispatch", "receive", "cancel"),
                     label + " event kind valid", str(event), quiet=True)
        if event["kind"] == "receipt":
            REPORT.check(event["id"] == "" and event["dst"] == "",
                         label + " receipt event has empty id/dst", str(event), quiet=True)

def launch(exepath, dbpath):
    proc = subprocess.Popen([exepath, "--addr", "127.0.0.1:0", "--db", dbpath],
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                            stdin=subprocess.DEVNULL, text=True, bufsize=1)
    try:
        holder = {}
        def first_line_reader():
            holder["line"] = proc.stdout.readline()
        def drain_stream(stream):
            for _ in stream:
                pass
        threading.Thread(target=drain_stream, args=(proc.stderr,), daemon=True).start()
        reader_thread = threading.Thread(target=first_line_reader, daemon=True)
        reader_thread.start()
        reader_thread.join(timeout=START_TIMEOUT)
        line = (holder.get("line") or "").strip()
        match = re.match(r"^http://127\.0\.0\.1:(\d+)$", line)
        if not match:
            raise RuntimeError("startup line invalid: " + repr(line))
        threading.Thread(target=drain_stream, args=(proc.stdout,), daemon=True).start()
        return proc, int(match.group(1))
    except Exception:
        if proc.poll() is None:
            proc.kill()
        proc.wait(timeout=10)
        raise

def error_shape(reply):
    body = reply["json"]
    return isinstance(body, dict) and isinstance(body.get("error"), str) and body["error"] != ""

def phase0_sanity():
    REPORT.check(http_call("GET", "/health")["json"] == {"ok": True}, "T0 health {\"ok\":true}")
    bad_cases = [
        ("extra field", {"key": "bad1", "src": "BADW", "sku": "BADS", "qty": 5, "extra": 1}),
        ("missing qty", {"key": "bad2", "src": "BADW", "sku": "BADS"}),
        ("string qty", {"key": "bad3", "src": "BADW", "sku": "BADS", "qty": "5"}),
        ("bad charset", {"key": "bad4", "src": "W#1", "sku": "BADS", "qty": 5}),
        ("qty zero", {"key": "bad5", "src": "BADW", "sku": "BADS", "qty": 0}),
        ("qty too big", {"key": "bad6", "src": "BADW", "sku": "BADS", "qty": 1000001}),
        ("key too long", {"key": "z" * 49, "src": "BADW", "sku": "BADS", "qty": 1}),
        ("empty key", {"key": "", "src": "BADW", "sku": "BADS", "qty": 1}),
    ]
    for why, payload in bad_cases:
        reply = http_call("POST", "/receipts", payload)
        REPORT.check(reply["status"] == 400 and error_shape(reply), "T0 400 " + why,
                     "status=" + str(reply["status"]), quiet=True)
    same_end = http_call("POST", "/transfers",
                         {"key": "sameend", "id": "sd1", "src": "BADW", "dst": "BADW", "sku": "BADS", "qty": 1})
    REPORT.check(same_end["status"] in (400, 409), "T0 src==dst rejected", "status=" + str(same_end["status"]))
    for label, method, path in (("stock 404", "GET", "/stock/NeverWh/NeverSku"),
                                ("transfer 404", "GET", "/transfers/NeverDoc"),
                                ("summary 404", "GET", "/summary/NeverSku")):
        reply = http_call(method, path)
        REPORT.check(reply["status"] == 404 and error_shape(reply), "T0 " + label, "status=" + str(reply["status"]))
    for label, method, path in (("GET /receipts", "GET", "/receipts"), ("DELETE /health", "DELETE", "/health")):
        reply = http_call(method, path)
        REPORT.check(reply["status"] == 405 and error_shape(reply), "T0 405 " + label, "status=" + str(reply["status"]))
    multi = http_call("POST", "/receipts", raw='{"key":"mp1","src":"BADW","sku":"BADS","qty":1}{"key":"mp2"}')
    REPORT.check(multi["status"] == 400 and error_shape(multi), "T0 400 multi-segment body", "status=" + str(multi["status"]))
    malformed = http_call("POST", "/receipts", raw='{"key": oops}')
    REPORT.check(malformed["status"] == 400 and error_shape(malformed), "T0 400 malformed json", "status=" + str(malformed["status"]))

def phase_key_semantics():
    do_write("dup-k", "POST", "/receipts", {"key": "dup-k", "src": "DUPW", "sku": "DUPSKU", "qty": 3}, "receipt")
    conflict = http_call("POST", "/receipts", {"key": "dup-k", "src": "DUPW", "sku": "DUPSKU", "qty": 5})
    REPORT.check(conflict["status"] == 409 and error_shape(conflict), "same key other semantics -> 409",
                 "status=" + str(conflict["status"]))
    replay = http_call("POST", "/receipts", {"key": "dup-k", "src": "DUPW", "sku": "DUPSKU", "qty": 3})
    REPORT.check(replay["status"] == 200 and replay["json"] == FIRST["dup-k"]["json"],
                 "same-key replay returns first-success JSON", replay["text"][:160])
    check_stock("DUPW", "DUPSKU", "T0b", quiet=True)
    fail_payload = {"key": "free-k", "id": "freedoc", "src": "FREEW", "dst": "FREEW2", "sku": "FREESKU", "qty": 99}
    failed = http_call("POST", "/transfers", fail_payload)
    REPORT.check(failed["status"] == 409 and error_shape(failed), "no-stock transfer -> 409", "status=" + str(failed["status"]))
    reuse_payload = {"key": "free-k", "src": "FREEW", "sku": "FREESKU", "qty": 4}
    reused = http_call("POST", "/receipts", reuse_payload)
    if REPORT.check(reused["status"] == 200, "failed request did not consume key", "status=" + str(reused["status"])):
        record_first("free-k", "POST", "/receipts", reuse_payload, reused, "receipt")
        apply_model("receipt", reuse_payload)
    REPORT.count("key-semantics applied writes", EVENT_COUNT)

def phase_oversell():
    do_write("r-a1", "POST", "/receipts", {"key": "r-a1", "src": "WH1", "sku": "SKU_A", "qty": 7}, "receipt")
    tasks = [("POST", "/transfers", {"key": "k1-%02d" % i, "id": "t1-%02d" % i,
                                     "src": "WH1", "dst": "WH2", "sku": "SKU_A", "qty": 1})
             for i in range(20)]
    results, errors = barrier_fire(tasks)
    REPORT.check(all(e is None for e in errors), "T1 no transport errors",
                 str([e for e in errors if e]))
    wins = [i for i in range(20) if results[i] and results[i]["status"] == 200]
    rejects = [i for i in range(20) if results[i] and results[i]["status"] == 409]
    REPORT.count("T1 contenders", 20)
    REPORT.count("T1 reserved (200)", len(wins))
    REPORT.count("T1 rejected (409)", len(rejects))
    REPORT.check(len(wins) == 7, "T1 exactly 7 reserved", "wins=" + str(len(wins)))
    REPORT.check(len(rejects) == 13, "T1 exactly 13 rejected", "rejects=" + str(len(rejects)))
    if rejects:
        REPORT.check(error_shape(results[rejects[0]]), "T1 reject carries error string", results[rejects[0]]["text"][:120])
    reserved_docs = 0
    for i in wins:
        payload = tasks[i][2]
        body = results[i]["json"] or {}
        if body.get("state") == "reserved":
            reserved_docs += 1
        record_first(payload["key"], "POST", "/transfers", payload, results[i], "reserve")
        apply_model("reserve", payload)
    REPORT.count("T1 success bodies state=reserved", reserved_docs)
    REPORT.check(reserved_docs == len(wins), "T1 every success returns reserved doc")
    for i in range(20):
        if i not in wins:
            REPORT.check(http_call("GET", "/transfers/t1-%02d" % i)["status"] == 404,
                         "T1 rejected id not created", "", quiet=True)
    REPORT.check(http_call("GET", "/transfers/t1-00")["status"] in (200, 404), "T1 doc lookup sane")
    check_stock("WH1", "SKU_A", "T1")
    check_stock("WH2", "SKU_A", "T1", quiet=True)
    check_summary("SKU_A", 7, "T1")

def phase_same_key():
    payload_r = {"key": "r-same", "src": "WH3", "sku": "SKU_S", "qty": 5}
    tasks = [("POST", "/receipts", payload_r) for _ in range(16)]
    results, errors = barrier_fire(tasks)
    REPORT.check(all(e is None for e in errors), "T2a no transport errors", str([e for e in errors if e]))
    statuses = [results[i]["status"] if results[i] else 0 for i in range(16)]
    bodies = set(results[i]["text"] for i in range(16) if results[i] and results[i]["status"] == 200)
    REPORT.count("T2a same-key receipters", 16)
    REPORT.count("T2a 200s", statuses.count(200))
    REPORT.count("T2a 409s", statuses.count(409))
    REPORT.check(statuses.count(200) == 16, "T2a all 16 return 200 (replay, never conflict on same semantics)",
                 "statuses=" + str(sorted(statuses)))
    REPORT.check(len(bodies) == 1, "T2a identical first-success JSON across contenders")
    record_first("r-same", "POST", "/receipts", payload_r, results[0], "receipt")
    apply_model("receipt", payload_r)
    check_stock("WH3", "SKU_S", "T2a")
    check_summary("SKU_S", 5, "T2a")

    do_write("r-t", "POST", "/receipts", {"key": "r-t", "src": "WH4", "sku": "SKU_T", "qty": 3}, "receipt")
    payload_t = {"key": "tr-same", "id": "tr-same-1", "src": "WH4", "dst": "WH9", "sku": "SKU_T", "qty": 1}
    tasks = [("POST", "/transfers", payload_t) for _ in range(8)]
    results, errors = barrier_fire(tasks)
    statuses = [results[i]["status"] if results[i] else 0 for i in range(8)]
    bodies = set(results[i]["text"] for i in range(8) if results[i] and results[i]["status"] == 200)
    REPORT.count("T2b same-key reservers", 8)
    REPORT.count("T2b 200s", statuses.count(200))
    REPORT.check(statuses.count(200) == 8, "T2b all 8 return 200", "statuses=" + str(sorted(statuses)))
    REPORT.check(len(bodies) == 1, "T2b identical JSON")
    record_first("tr-same", "POST", "/transfers", payload_t, results[0], "reserve")
    apply_model("reserve", payload_t)
    REPORT.check(STOCK_MODEL[("WH4", "SKU_T")]["reserved"] == 1,
                 "T2b single reservation despite 8 concurrent same-key writes",
                 "reserved=" + str(STOCK_MODEL[("WH4", "SKU_T")]["reserved"]))
    check_stock("WH4", "SKU_T", "T2b")
    check_summary("SKU_T", 3, "T2b")

def phase_cancel_dispatch_race():
    do_write("r-c", "POST", "/receipts", {"key": "r-c", "src": "WH1", "sku": "SKU_C", "qty": 20}, "receipt")
    for i in range(20):
        do_write("k3-%02d" % i, "POST", "/transfers",
                 {"key": "k3-%02d" % i, "id": "t3-%02d" % i, "src": "WH1", "dst": "WH2", "sku": "SKU_C", "qty": 1},
                 "reserve")
    dispatch_wins = cancel_wins = both_ok = neither_ok = 0
    for i in range(20):
        docid = "t3-%02d" % i
        tasks = [("POST", "/transfers/" + docid + "/dispatch", {"key": "dk-%02d" % i}),
                 ("POST", "/transfers/" + docid + "/cancel", {"key": "ck-%02d" % i})]
        results, errors = barrier_fire(tasks)
        REPORT.check(errors == [None, None], "T3 iter %02d transport clean" % i, str(errors), quiet=True)
        statuses = [results[j]["status"] if results[j] else 0 for j in range(2)]
        okcount = statuses.count(200)
        if okcount == 2:
            both_ok += 1
        if okcount == 0:
            neither_ok += 1
        REPORT.check(okcount == 1, "T3 iter %02d exactly one of dispatch/cancel wins" % i,
                     "statuses=" + str(statuses), quiet=True)
        if okcount != 1:
            continue
        winner = statuses.index(200)
        loser = 1 - winner
        kind = "dispatch" if winner == 0 else "cancel"
        REPORT.check(statuses[loser] == 409 and error_shape(results[loser]),
                     "T3 iter %02d loser gets 409 with error" % i, "loser status=" + str(statuses[loser]), quiet=True)
        doc = http_call("GET", "/transfers/" + docid)["json"] or {}
        REPORT.check(doc.get("state") == ("transit" if kind == "dispatch" else "cancelled"),
                     "T3 iter %02d persisted state matches winner" % i, str(doc), quiet=True)
        method, path, payload = tasks[winner]
        record_first(payload["key"], method, path, payload, results[winner], kind)
        apply_model(kind, payload, docid)
        if kind == "dispatch":
            dispatch_wins += 1
        else:
            cancel_wins += 1
    REPORT.count("T3 iterations", 20)
    REPORT.count("T3 dispatch wins", dispatch_wins)
    REPORT.count("T3 cancel wins", cancel_wins)
    REPORT.count("T3 double-success iterations", both_ok)
    REPORT.count("T3 no-success iterations", neither_ok)
    REPORT.check(both_ok == 0, "T3 no iteration applied twice")
    REPORT.check(neither_ok == 0, "T3 no iteration lost both racers")
    REPORT.check(dispatch_wins + cancel_wins == 20, "T3 every doc resolved exactly once",
                 "resolved=" + str(dispatch_wins + cancel_wins))
    still_reserved = [d for d in TRANSFERS_MODEL if d.startswith("t3-") and TRANSFERS_MODEL[d]["state"] == "reserved"]
    REPORT.check(not still_reserved, "T3 no doc left reserved", str(still_reserved))
    check_stock("WH1", "SKU_C", "T3")
    check_summary("SKU_C", 20, "T3")

def phase_crash_setup():
    do_write("rr-1", "POST", "/receipts", {"key": "rr-1", "src": "W5", "sku": "SKU_Z", "qty": 10}, "receipt")
    do_write("rr-2", "POST", "/receipts", {"key": "rr-2", "src": "W6", "sku": "SKU_Z", "qty": 9}, "receipt")
    do_write("rr-3", "POST", "/receipts", {"key": "rr-3", "src": "W5", "sku": "SKU_Y", "qty": 6}, "receipt")
    do_write("trk-A", "POST", "/transfers", {"key": "trk-A", "id": "tr-A", "src": "W5", "dst": "W7", "sku": "SKU_Z", "qty": 2}, "reserve")
    do_write("trk-B", "POST", "/transfers", {"key": "trk-B", "id": "tr-B", "src": "W5", "dst": "W7", "sku": "SKU_Z", "qty": 3}, "reserve")
    do_write("trk-C", "POST", "/transfers", {"key": "trk-C", "id": "tr-C", "src": "W6", "dst": "W8", "sku": "SKU_Z", "qty": 5}, "reserve")
    do_write("trk-D", "POST", "/transfers", {"key": "trk-D", "id": "tr-D", "src": "W5", "dst": "W7", "sku": "SKU_Z", "qty": 1}, "reserve")
    do_write("dsp-B", "POST", "/transfers/tr-B/dispatch", {"key": "dsp-B"}, "dispatch", "tr-B")
    do_write("dsp-C", "POST", "/transfers/tr-C/dispatch", {"key": "dsp-C"}, "dispatch", "tr-C")
    do_write("rcv-C", "POST", "/transfers/tr-C/receive", {"key": "rcv-C"}, "receive", "tr-C")
    do_write("cnl-D", "POST", "/transfers/tr-D/cancel", {"key": "cnl-D"}, "cancel", "tr-D")
    snapshot_docs = {}
    for docid in TRANSFERS_MODEL:
        snapshot_docs[docid] = http_call("GET", "/transfers/" + docid)["json"]
    events_before = http_call("GET", "/events")["json"]
    return snapshot_docs, events_before

def phase_reopen_validate(snapshot_docs, events_before):
    REPORT.phase("reopened on port %d (same db)" % PORT)
    REPORT.check(http_call("GET", "/health")["json"] == {"ok": True}, "reopen health")
    state_diff = 0
    for docid, expected in snapshot_docs.items():
        got = http_call("GET", "/transfers/" + docid)["json"]
        if got != expected:
            state_diff += 1
            print("  doc " + docid + " before=" + str(expected) + " after=" + str(got), flush=True)
    REPORT.check(state_diff == 0, "all transfer docs persisted byte-for-state", "diff=" + str(state_diff))
    REPORT.count("persisted transfer docs", len(snapshot_docs))
    transit_docs = [d for d, v in TRANSFERS_MODEL.items() if v["state"] == "transit"]
    REPORT.count("in-transit docs", len(transit_docs))
    for docid in transit_docs:
        got = http_call("GET", "/transfers/" + docid)["json"] or {}
        REPORT.check(got.get("state") == "transit", "reopen in-transit doc " + docid + " still transit", str(got), quiet=True)
    stock_diff = 0
    for (src, sku) in STOCK_MODEL:
        if not check_stock(src, sku, "reopen", quiet=True):
            stock_diff += 1
    REPORT.count("stock cells verified", len(STOCK_MODEL))
    REPORT.check(stock_diff == 0, "all stock cells persisted", "mismatches=" + str(stock_diff))
    replay_mismatch = 0
    for key, record in FIRST.items():
        reply = http_call(record["method"], record["path"], record["payload"])
        if not (reply["status"] == 200 and reply["json"] == record["json"]):
            replay_mismatch += 1
            print("  replay " + key + " status=" + str(reply["status"]) + " body=" + reply["text"][:160], flush=True)
    REPORT.count("replayed first-success writes", len(FIRST))
    REPORT.count("replay mismatches", replay_mismatch)
    REPORT.check(replay_mismatch == 0, "every pre-crash write replays its first-success JSON")
    events_after_replays = http_call("GET", "/events")["json"]
    REPORT.check(events_after_replays == events_before, "replays did not duplicate events or state")
    cross = http_call("POST", "/transfers", {"key": "r-a1", "id": "crossdoc", "src": "WH1", "dst": "WH2", "sku": "SKU_A", "qty": 1})
    REPORT.check(cross["status"] == 409, "cross-endpoint success-key reuse still 409 after reopen",
                 "status=" + str(cross["status"]))
    after_cross = http_call("POST", "/receipts", FIRST["dup-k"]["payload"])
    REPORT.check(after_cross["status"] == 200 and after_cross["json"] == FIRST["dup-k"]["json"],
                 "rejected reuse did not disturb dedup entry")
    do_write("post-kill-1", "POST", "/receipts", {"key": "post-kill-1", "src": "W5", "sku": "SKU_W", "qty": 2}, "receipt")
    fresh_payload = {"key": "post-kill-2", "id": "pk-2", "src": "W5", "dst": "W7", "sku": "SKU_W", "qty": 1}
    fresh = http_call("POST", "/transfers", fresh_payload)
    REPORT.check(fresh["status"] == 200, "fresh write works after reopen", "status=" + str(fresh["status"]))
    if fresh["status"] == 200:
        record_first("post-kill-2", "POST", "/transfers", fresh_payload, fresh, "reserve")
        apply_model("reserve", fresh_payload)
    check_summary("SKU_A", 7, "reopen")
    check_summary("SKU_S", 5, "reopen")
    check_summary("SKU_T", 3, "reopen")
    check_summary("SKU_C", 20, "reopen")
    check_summary("SKU_Z", 19, "reopen")
    check_summary("SKU_Y", 6, "reopen")
    check_summary("SKU_W", 2, "reopen")
    check_events("reopen")
    REPORT.count("total successful changes", EVENT_COUNT)
    REPORT.count("tracked idempotency keys", len(FIRST))

def stop_owned_process(proc):
    if proc is None:
        return
    if proc.poll() is None:
        proc.kill()
    try:
        proc.wait(timeout=10)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait(timeout=10)

def remove_workdir(workdir):
    expected_parent = os.path.abspath(tempfile.gettempdir())
    absolute_workdir = os.path.abspath(workdir)
    if (os.path.dirname(absolute_workdir) != expected_parent
            or not os.path.basename(absolute_workdir).startswith("depotflow1412-race-")
            or os.path.islink(absolute_workdir)):
        raise RuntimeError("refusing to remove unexpected race-suite temp directory: " + absolute_workdir)
    shutil.rmtree(absolute_workdir)

def main():
    if len(sys.argv) != 2:
        print("usage: python -B race.py <depot binary>")
        return 2
    exepath = os.path.abspath(sys.argv[1])
    if not os.path.isfile(exepath):
        print("MISSING_BINARY " + exepath + " :: product not built yet; save suite and wait")
        return 3
    workdir = tempfile.mkdtemp(prefix="depotflow1412-race-")
    dbpath = os.path.join(workdir, "depot-%d-%d.db" % (os.getpid(), int(time.time() * 1000)))
    print("exe=" + exepath + "\ndb=" + dbpath, flush=True)
    proc_initial = None
    proc_reopened = None
    try:
        global PORT
        proc_initial, PORT = launch(exepath, dbpath)
        print("depot pid=%d listening on 127.0.0.1:%d" % (proc_initial.pid, PORT), flush=True)
        REPORT.phase("T0 contract sanity")
        phase0_sanity()
        REPORT.phase("T0b key semantics")
        phase_key_semantics()
        REPORT.phase("T1 oversell race: 20 contenders, 7 units")
        phase_oversell()
        check_events("T1")
        REPORT.phase("T2 concurrent same-key idempotency")
        phase_same_key()
        check_events("T2")
        REPORT.phase("T3 cancel vs dispatch race x20")
        phase_cancel_dispatch_race()
        check_events("T3")
        REPORT.phase("T4 pre-crash ledger")
        snapshot_docs, events_before = phase_crash_setup()
        check_events("T4")
        REPORT.count("pre-crash events", events_before.get("count"))
        stop_owned_process(proc_initial)
        print("force-killed our subprocess pid only", flush=True)
        time.sleep(0.5)
        REPORT.phase("T4 reopen same DB after force kill")
        proc_reopened, PORT = launch(exepath, dbpath)
        phase_reopen_validate(snapshot_docs, events_before)
    except Exception as fatal:
        import traceback
        traceback.print_exc()
        REPORT.failures.append("FATAL :: " + repr(fatal))
    finally:
        for owned_proc in (proc_initial, proc_reopened):
            try:
                stop_owned_process(owned_proc)
            except Exception as cleanup_error:
                REPORT.failures.append("CLEANUP :: " + repr(cleanup_error))
                print("[FAIL] process cleanup :: " + repr(cleanup_error), flush=True)
        try:
            remove_workdir(workdir)
        except Exception as cleanup_error:
            REPORT.failures.append("CLEANUP :: " + repr(cleanup_error))
            print("[FAIL] temp directory cleanup :: " + repr(cleanup_error), flush=True)
    print("\n===== SUMMARY =====", flush=True)
    print("checks=" + str(REPORT.checks) + " failures=" + str(len(REPORT.failures)), flush=True)
    for failure in REPORT.failures:
        print(" - " + failure, flush=True)
    print("RESULT: " + ("ALL PASS" if not REPORT.failures else "FAILED"), flush=True)
    return 0 if not REPORT.failures else 1

if __name__ == "__main__":
    sys.exit(main())
