#!/usr/bin/env python3
"""DepotFlow README v1 black-box functional suite (@spec / API_blackbox).

Usage: python -B functional.py <binary-path>
Starts one private 127.0.0.1:0 subprocess with a unique temp DB and asserts the
whole v1 contract over HTTP only: every endpoint, strict-field and null
rejection, state conflicts, key replay, conservation and the >100 event window.
Stdlib only. Never modifies the product. Concurrency/recovery belongs to @race.
"""
import http.client
import json
import os
import queue
import re
import shutil
import subprocess
import sys
import tempfile
import threading

CHECKS = 0
REQUESTS = 0
FAILS = []
NOTES = []
HOST = "127.0.0.1"
PORT = 0
STDERR = []
OPS = []          # every successful write, in order, as an event expectation
STOCK = {}        # (src, sku) -> [on_hand, reserved]
DOCS = {}         # transfer id -> doc fields
RECV = {}         # sku -> cumulative received qty
FIRST = {}        # key -> (path, body, first success response)
DROP = object()
STOCK_KEYS = ("src", "sku", "on_hand", "reserved", "available")
DOC_KEYS = ("id", "src", "dst", "sku", "qty", "state")
SUM_KEYS = ("sku", "on_hand", "reserved", "available", "in_transit", "total", "warehouses")
EVENT_KEYS = ("seq", "key", "kind", "id", "src", "dst", "sku", "qty")
EVENT_WINDOW = 100


def check(condition, name, *detail):
    global CHECKS
    CHECKS += 1
    if not condition:
        FAILS.append((name, detail))
        print("  FAIL %s :: %r" % (name, detail))


def req(method, path, body=None, raw=None):
    """Return (status, decoded json or None, note). status 0 means transport error."""
    global REQUESTS
    REQUESTS += 1
    payload = raw.encode() if isinstance(raw, str) else raw
    if payload is None and body is not None:
        payload = json.dumps(body).encode()
    headers = {"Content-Type": "application/json"} if payload is not None else {}
    conn = http.client.HTTPConnection(HOST, PORT, timeout=15)
    try:
        conn.request(method, path, body=payload, headers=headers)
        resp = conn.getresponse()
        status, data = resp.status, resp.read()
    except Exception as exc:
        return 0, None, "transport %s" % exc
    finally:
        conn.close()
    try:
        return status, json.loads(data.decode("utf-8")), ""
    except Exception:
        return status, None, "body:" + data[:120].decode("utf-8", "replace")


def good(status, obj, name):
    check(status == 200 and isinstance(obj, dict), name, status, obj)
    return obj if isinstance(obj, dict) else {}


def bad(status, obj, code, name):
    msg = obj.get("error") if isinstance(obj, dict) else None
    check(status == code and isinstance(msg, str) and msg != "", name, code, obj)


def want(method, path, code, name, body=None, raw=None):
    bad(*req(method, path, body, raw)[:2], code, name)


def cell(src, sku):
    return STOCK.setdefault((src, sku), [0, 0])


def expect_stock(obj, src, sku, name):
    on_hand, reserved = cell(src, sku)
    check(all(field in obj for field in STOCK_KEYS), name + ":stock-fields", sorted(obj))
    check(obj.get("src") == src and obj.get("sku") == sku, name + ":stock-ids", obj)
    check(obj.get("on_hand") == on_hand, name + ":stock-on_hand", obj, on_hand)
    check(obj.get("reserved") == reserved, name + ":stock-reserved", obj, on_hand)
    check(obj.get("available") == on_hand - reserved, name + ":stock-available", obj, on_hand)
    extra = set(obj) - set(STOCK_KEYS)
    if extra:
        NOTES.append("%s extra stock fields %s" % (name, sorted(extra)))


def expect_doc(obj, doc_id, name):
    doc = DOCS[doc_id]
    check(all(field in obj for field in DOC_KEYS), name + ":doc-fields", sorted(obj))
    check([obj.get(field) for field in DOC_KEYS] == [doc[field] for field in DOC_KEYS], name + ":doc", obj, doc)


def do_receipt(key, src, sku, qty, name):
    path, body = "/receipts", {"key": key, "src": src, "sku": sku, "qty": qty}
    status, obj, note = req("POST", path, body)
    if not good(status, obj, name + ":receipt"):
        return
    cell(src, sku)[0] += qty
    RECV[sku] = RECV.get(sku, 0) + qty
    OPS.append({"kind": "receipt", "key": key, "id": "", "src": src, "dst": "", "sku": sku, "qty": qty})
    FIRST[key] = (path, body, obj)
    expect_stock(obj, src, sku, name)


def do_transfer(key, doc_id, src, dst, sku, qty, name):
    path = "/transfers"
    body = {"key": key, "id": doc_id, "src": src, "dst": dst, "sku": sku, "qty": qty}
    status, obj, note = req("POST", path, body)
    if not good(status, obj, name + ":reserve"):
        return
    cell(src, sku)[1] += qty
    DOCS[doc_id] = {"id": doc_id, "src": src, "dst": dst, "sku": sku, "qty": qty, "state": "reserved"}
    OPS.append({"kind": "reserve", "key": key, "id": doc_id, "src": src, "dst": dst, "sku": sku, "qty": qty})
    FIRST[key] = (path, body, obj)
    expect_doc(obj, doc_id, name)


def do_sub(op, key, doc_id, name):
    path = "/transfers/%s/%s" % (doc_id, op)
    doc = DOCS[doc_id]
    status, obj, note = req("POST", path, {"key": key})
    if not good(status, obj, name + ":" + op):
        return
    src, dst, sku, qty = doc["src"], doc["dst"], doc["sku"], doc["qty"]
    if op == "dispatch":
        cell(src, sku)[0] -= qty
        cell(src, sku)[1] -= qty
    elif op == "receive":
        cell(dst, sku)[0] += qty
    else:
        cell(src, sku)[1] -= qty
    doc["state"] = {"dispatch": "transit", "receive": "received", "cancel": "cancelled"}[op]
    OPS.append({"kind": op, "key": key, "id": doc_id, "src": src, "dst": dst, "sku": sku, "qty": qty})
    FIRST[key] = (path, {"key": key}, obj)
    expect_doc(obj, doc_id, name)


def start(binary, dbpath, workdir):
    proc = subprocess.Popen([binary, "--addr", "127.0.0.1:0", "--db", dbpath], cwd=workdir,
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def pump_err():
        for line in proc.stderr:
            if len(STDERR) < 40:
                STDERR.append(line.decode("utf-8", "replace").rstrip())

    try:
        box = queue.Queue()
        threading.Thread(target=lambda: box.put(proc.stdout.readline()), daemon=True).start()
        threading.Thread(target=pump_err, daemon=True).start()
        line = box.get(timeout=45).decode("utf-8", "replace").strip()
        check(re.fullmatch(r"http://127\.0\.0\.1:[1-9][0-9]{0,4}", line) is not None, "A1:stdout-first-line-address", line)
        global PORT
        HOSTNAME, PORT = line[len("http://"):].split(":")
        PORT = int(PORT)
        check(HOSTNAME == "127.0.0.1", "A2:loopback-only", HOSTNAME)
        check(proc.poll() is None, "A3:process alive", proc.poll())
        print("server pid=%s url=http://%s:%s db=%s" % (proc.pid, HOSTNAME, PORT, dbpath))
        return proc
    except queue.Empty:
        stop_owned_process(proc)
        raise SystemExit("FATAL: no stdout address line within 45s; stderr=%r" % (STDERR[-5:],))
    except Exception:
        stop_owned_process(proc)
        raise


def stop_owned_process(proc):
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
            or not os.path.basename(absolute_workdir).startswith("depotflow-spec-")
            or os.path.islink(absolute_workdir)):
        raise RuntimeError("refusing to remove unexpected functional-suite temp directory: " + absolute_workdir)
    shutil.rmtree(absolute_workdir)


def section_routes():
    health = good(*req("GET", "/health")[:2], "B1:GET /health")
    check(health.get("ok") is True, "B2:health.ok is true", health)
    want("POST", "/health", 405, "B3:POST /health 405", {})
    want("GET", "/receipts", 405, "B4:GET /receipts 405")
    want("PUT", "/events", 405, "B5:PUT /events 405", {})
    want("DELETE", "/stock/W1/S1", 405, "B6:DELETE /stock 405")
    want("GET", "/transfers/ANY/dispatch", 405, "B7:GET sub-resource 405")
    want("GET", "/nope", 404, "B8:unknown path 404")
    want("POST", "/nope", 404, "B9:unknown route 404", {"key": "ANY"})
    want("GET", "/transfers/nope", 404, "B10:missing doc 404")
    want("GET", "/stock/nope/nope", 404, "B11:missing stock 404")
    want("GET", "/summary/nope", 404, "B12:missing summary 404")
    want("POST", "/transfers/nope/dispatch", 404, "B13:sub-resource missing doc 404", {"key": "B13"})


def section_receipts():
    do_receipt("R-1", "W1", "S1", 100, "C1")
    do_receipt("R-2", "W2", "S1", 10, "C2")
    do_receipt("R-3", "W1", "S2", 7, "C3")
    expect_stock(good(*req("GET", "/stock/W1/S1")[:2], "C4:GET /stock"), "W1", "S1", "C4")


def section_lifecycle():
    do_transfer("T-1", "TR-1", "W1", "W2", "S1", 60, "D1")
    do_transfer("T-2", "TR-2", "W1", "W2", "S1", 25, "D2")
    do_sub("dispatch", "D-1", "TR-1", "D3")
    do_sub("receive", "RC-1", "TR-1", "D4:receive after transit")
    do_sub("cancel", "C-1", "TR-2", "D5:cancel releases freeze")
    expect_doc(good(*req("GET", "/transfers/TR-1")[:2], "D6:GET /transfers"), "TR-1", "D6")
    check(DOCS["TR-1"]["state"] == "received", "D7:received state", DOCS["TR-1"])
    check(DOCS["TR-2"]["state"] == "cancelled", "D8:cancelled state", DOCS["TR-2"])


def section_conflicts():
    do_receipt("R-4", "W3", "S3", 5, "E1")
    want("POST", "/transfers", 409, "E2:insufficient stock 409",
         {"key": "T-OVER", "id": "TR-OVER", "src": "W3", "dst": "W1", "sku": "S3", "qty": 6})
    want("GET", "/transfers/TR-OVER", 404, "E2b:failed transfer not persisted")
    do_transfer("T-9", "TR-9", "W3", "W1", "S3", 5, "E3:qty equals available")
    want("POST", "/transfers", 409, "E4:duplicate doc id 409",
         {"key": "T-DUP", "id": "TR-9", "src": "W3", "dst": "W1", "sku": "S3", "qty": 1})
    want("POST", "/transfers/TR-9/receive", 409, "E5:receive while reserved 409", {"key": "X-1"})
    do_sub("dispatch", "D-9", "TR-9", "E6")
    want("POST", "/transfers/TR-9/dispatch", 409, "E7:dispatch twice 409", {"key": "X-2"})
    want("POST", "/transfers/TR-9/cancel", 409, "E8:cancel while transit 409", {"key": "X-3"})
    want("POST", "/transfers/TR-1/dispatch", 409, "E9:dispatch after received 409", {"key": "X-4"})
    want("POST", "/transfers/TR-1/receive", 409, "E10:receive twice 409", {"key": "X-5"})
    want("POST", "/transfers/TR-1/cancel", 409, "E11:cancel after received 409", {"key": "X-6"})
    want("POST", "/transfers/TR-2/dispatch", 409, "E12:dispatch cancelled 409", {"key": "X-7"})
    want("POST", "/transfers/TR-2/receive", 409, "E13:receive cancelled 409", {"key": "X-8"})
    do_sub("receive", "RC-9", "TR-9", "E14:receive after transit")
    want("POST", "/transfers", 409, "E15:over available 409",
         {"key": "T-OVER2", "id": "TR-OVER2", "src": "W2", "dst": "W1", "sku": "S1", "qty": 71})


def section_replay():
    for key in ("R-1", "T-1", "D-1", "RC-1", "C-1", "T-9", "D-9", "RC-9"):
        path, body, first = FIRST[key]
        status, obj, note = req("POST", path, body)
        check(status == 200 and obj == first, "F1:replay first response " + key, status, obj, first)
    events = good(*req("GET", "/events")[:2], "F2:GET events")
    check(events.get("count") == len(OPS), "F3:replay adds no event", events.get("count"), len(OPS))
    expect_stock(good(*req("GET", "/stock/W1/S1")[:2], "F4:stock after replay"), "W1", "S1", "F4")
    expect_doc(good(*req("GET", "/transfers/TR-1")[:2], "F5:doc after replay"), "TR-1", "F5")
    want("POST", "/receipts", 409, "F6:reused key other endpoint", {"key": "T-1", "src": "W1", "sku": "S1", "qty": 5})
    want("POST", "/receipts", 409, "F7:reused key other qty", {"key": "R-1", "src": "W1", "sku": "S1", "qty": 99})
    want("POST", "/receipts", 409, "F8:reused key other sku", {"key": "R-1", "src": "W1", "sku": "S2", "qty": 100})
    want("POST", "/transfers", 409, "F9:reused key other doc",
         {"key": "T-9", "id": "TR-OTHER", "src": "W1", "dst": "W2", "sku": "S1", "qty": 1})
    want("POST", "/transfers/TR-2/dispatch", 409, "F10:reused key other doc path", {"key": "D-1"})
    path, body, first = FIRST["R-1"]
    status, obj, note = req("POST", path, body)
    check(status == 200 and obj == first, "F11:replay survives conflict", status, obj)
    want("POST", "/receipts", 400, "F12:key burned by rejected request",
         {"key": "FREE-1", "src": "W1", "sku": "S1", "qty": 0})
    do_receipt("FREE-1", "W1", "S2", 3, "F13:key reusable after 400")
    want("POST", "/transfers", 409, "F14:key burned by conflict",
         {"key": "FREE-2", "id": "TR-F2", "src": "W3", "dst": "W1", "sku": "S3", "qty": 9})
    do_transfer("FREE-2", "TR-F2", "W1", "W2", "S1", 4, "F15:key reusable after 409")


def rbase(request_key, **over):
    body = {"key": request_key, "src": "W1", "sku": "S1", "qty": 10}
    for field, value in over.items():
        if value is DROP:
            body.pop(field, None)
        else:
            body[field] = value
    return body


def xbase(request_key, **over):
    body = {"key": request_key, "id": "TR-VX", "src": "W1", "dst": "W2", "sku": "S1", "qty": 1}
    for field, value in over.items():
        if value is DROP:
            body.pop(field, None)
        else:
            body[field] = value
    return body


BAD_RECEIPT = [
    ("extra-field", rbase("V01", extra=1)),
    ("missing-key", rbase("V02", key=DROP)),
    ("missing-src", rbase("V03", src=DROP)),
    ("missing-sku", rbase("V04", sku=DROP)),
    ("missing-qty", rbase("V05", qty=DROP)),
    ("null-key", rbase("V06", key=None)),
    ("null-src", rbase("V07", src=None)),
    ("null-sku", rbase("V08", sku=None)),
    ("null-qty", rbase("V09", qty=None)),
    ("qty-zero", rbase("V10", qty=0)),
    ("qty-negative", rbase("V11", qty=-5)),
    ("qty-above-max", rbase("V12", qty=1000001)),
    ("qty-oversized", rbase("V13", qty=10 ** 12)),
    ("qty-string", rbase("V14", qty="10")),
    ("qty-fraction", rbase("V15", qty=1.5)),
    ("qty-int-as-float", rbase("V16", qty=4.0)),
    ("qty-bool", rbase("V17", qty=True)),
    ("qty-object", rbase("V18", qty={"n": 1})),
    ("qty-array", rbase("V19", qty=[1])),
    ("src-empty", rbase("V20", src="")),
    ("src-len49", rbase("V21", src="s" * 49)),
    ("src-dot", rbase("V22", src="W.1")),
    ("src-space", rbase("V23", src="W 1")),
    ("src-slash", rbase("V24", src="W/1")),
    ("src-unicode", rbase("V25", src="\u4ed3")),
    ("sku-empty", rbase("V26", sku="")),
    ("sku-len49", rbase("V27", sku="k" * 49)),
    ("sku-plus", rbase("V28", sku="S+1")),
    ("key-len49", rbase("k" * 49)),
    ("key-at", rbase("V30@")),
    ("key-empty", rbase("")),
    ("src-number", rbase("V32", src=7)),
    ("sku-bool", rbase("V33", sku=False)),
    ("key-object", rbase("V34", key={"k": 1})),
]

BAD_TRANSFER = [
    ("missing-id", xbase("W01", id=DROP)),
    ("missing-src", xbase("W02", src=DROP)),
    ("missing-dst", xbase("W03", dst=DROP)),
    ("missing-sku", xbase("W04", sku=DROP)),
    ("missing-qty", xbase("W05", qty=DROP)),
    ("missing-key", xbase("W06", key=DROP)),
    ("extra-field", xbase("W07", note="x")),
    ("src-equals-dst", xbase("W08", dst="W1")),
    ("id-empty", xbase("W09", id="")),
    ("id-len49", xbase("W10", id="d" * 49)),
    ("id-dot", xbase("W11", id="TR.11")),
    ("id-unicode", xbase("W12", id="TR\u4ed3")),
    ("null-dst", xbase("W13", dst=None)),
    ("qty-zero", xbase("W14", qty=0)),
    ("qty-string", xbase("W15", qty="1")),
    ("key-empty", xbase("", id="TR-W16")),
]

BAD_SUB = [
    ("missing-key", {}),
    ("null-key", {"key": None}),
    ("empty-key", {"key": ""}),
    ("extra-field", {"key": "Y04", "qty": 1}),
    ("key-number", {"key": 5}),
    ("key-len49", {"key": "y" * 49}),
]

BAD_RAW = [
    ("empty-body", ""),
    ("blank-body", "   "),
    ("not-json", "{"),
    ("json-array", "[1,2]"),
    ("json-scalar", "5"),
    ("json-null", "null"),
    ("two-objects", '{"key":"Z07","src":"W1","sku":"S1","qty":1}{"key":"Z08","src":"W1","sku":"S1","qty":1}'),
    ("trailing-garbage", '{"key":"Z09","src":"W1","sku":"S1","qty":1} ,{"key":"Z10"}'),
]


def section_invalid():
    before = good(*req("GET", "/events")[:2], "G0:events baseline").get("count")
    for label, body in BAD_RECEIPT:
        want("POST", "/receipts", 400, "G:receipt " + label, body)
    for label, body in BAD_TRANSFER:
        want("POST", "/transfers", 400, "G:transfer " + label, body)
    for label, body in BAD_SUB:
        want("POST", "/transfers/TR-F2/dispatch", 400, "G:sub " + label, body)
    for label, raw in BAD_RAW:
        want("POST", "/receipts", 400, "G:raw " + label, raw=raw)
    for path in ("/stock/W.1/S1", "/stock/" + "s" * 49 + "/S1", "/transfers/TR.11", "/summary/S1.1"):
        status, obj, note = req("GET", path)
        check(status in (400, 404) and isinstance(obj, dict) and bool(obj.get("error")), "G:path " + path, status, obj)
    do_receipt("V-OK48", "s" * 48, "k" * 48, 3, "G:id48-valid")
    do_receipt("V-OKCH", "W_ok-1", "S_ok-1", 2, "G:id-charset-valid")
    do_receipt("V-QMIN", "W1", "S4", 1, "G:qty-min-valid")
    do_receipt("V-QMAX", "W1", "S5", 1000000, "G:qty-max-valid")
    do_transfer("V-XMAX", "TR-XMAX", "W1", "W2", "S5", 1000000, "G:qty-max-transfer")
    do_sub("cancel", "V-XCAN", "TR-XMAX", "G:cancel-qty-max")
    after = good(*req("GET", "/events")[:2], "G:events after probes").get("count")
    check(after - before == 6, "G:rejected requests write no event", before, after)
    check(DOCS["TR-F2"]["state"] == "reserved", "G:sub probes left doc intact", DOCS["TR-F2"])
    check("TR-VX" not in DOCS and "TR-OVER" not in DOCS, "G:rejected docs absent", sorted(DOCS))


def section_events():
    index = 0
    while len(OPS) < 108:
        index += 1
        do_receipt("BK-%d" % index, "VW%d" % index, "AGG", 1, "H:bulk%d" % index)
    do_transfer("BT-1", "TR-B1", "VW1", "VW2", "AGG", 1, "H:bulk-reserve")
    do_sub("dispatch", "BD-1", "TR-B1", "H:bulk-dispatch")
    body = good(*req("GET", "/events")[:2], "H:GET events over 100")
    count, events = body.get("count"), body.get("events")
    check(isinstance(count, int) and count == len(OPS) and len(OPS) > EVENT_WINDOW, "H:count is all successes", count, len(OPS))
    if not isinstance(events, list):
        events = []
    check(len(events) == EVENT_WINDOW, "H:window capped at 100", len(events))
    check(all(field in event for event in events for field in EVENT_KEYS), "H:event fields complete",
          sorted(set(EVENT_KEYS) - set(events[0])) if events else "no events")
    seqs = [event.get("seq") for event in events]
    check(all(nxt - prev == 1 for prev, nxt in zip(seqs, seqs[1:])), "H:seq ascending contiguous", seqs[:2])
    check(seqs and seqs[-1] == count, "H:last seq equals count", seqs[-1:] and seqs[-1], count)
    tail = OPS[-len(events):]
    mismatched = [position for position, (event, logged) in enumerate(zip(events, tail))
                  if any(event.get(field) != logged[field] for field in ("key", "kind", "id", "src", "dst", "sku", "qty"))]
    check(not mismatched, "H:recent window matches op log", mismatched[:5])
    loose = [event for event in events if event.get("kind") == "receipt" and (event.get("id") != "" or event.get("dst") != "")]
    check(not loose, "H:receipt id/dst are empty strings", loose[:2])
    kinds = set(event.get("kind") for event in events)
    check(kinds <= set(("receipt", "reserve", "dispatch", "receive", "cancel")), "H:kinds within contract", kinds)
    print("events: count=%s window=%d ops=%d" % (count, len(events), len(OPS)))


def section_summary():
    for sku, received in sorted(RECV.items()):
        body = good(*req("GET", "/summary/" + sku)[:2], "J:summary " + sku)
        check(all(field in body for field in SUM_KEYS), "J:fields " + sku, sorted(body))
        cells = {key: value for key, value in STOCK.items() if key[1] == sku}
        on_hand = sum(value[0] for value in cells.values())
        reserved = sum(value[1] for value in cells.values())
        transit = sum(doc["qty"] for doc in DOCS.values() if doc["sku"] == sku and doc["state"] == "transit")
        check(body.get("on_hand") == on_hand, "J:on_hand " + sku, body.get("on_hand"), on_hand)
        check(body.get("reserved") == reserved, "J:reserved " + sku, body.get("reserved"), reserved)
        check(body.get("available") == on_hand - reserved, "J:available " + sku, body.get("available"), on_hand - reserved)
        check(body.get("in_transit") == transit, "J:in_transit " + sku, body.get("in_transit"), transit)
        check(body.get("total") == on_hand + transit, "J:total is on_hand+in_transit " + sku, body.get("total"), on_hand + transit)
        check(body.get("total") == received, "J:conservation total==cumulative receipts " + sku, body.get("total"), received)
        wares = body.get("warehouses") if isinstance(body.get("warehouses"), list) else []
        check(len(wares) == len(cells), "J:warehouse count " + sku, len(wares), len(cells))
        check([ware.get("src") for ware in wares] == sorted(key[0] for key in cells), "J:warehouses ascending " + sku,
              [ware.get("src") for ware in wares][:6])
        for ware in (wares if len(wares) <= 20 else wares[:5]):
            expect_stock(ware, ware.get("src"), sku, "J:warehouse " + str(ware.get("src")))
    missing = []
    for (src, sku), value in sorted(STOCK.items()):
        status, obj, note = req("GET", "/stock/%s/%s" % (src, sku))
        if status != 200 or not isinstance(obj, dict):
            missing.append((src, sku, status))
        elif [obj.get("on_hand"), obj.get("reserved")] != value:
            missing.append((src, sku, obj))
    check(not missing, "J:every model cell readable via GET /stock", missing[:3])
    print("model: skus=%d stock-cells=%d docs=%d successful-writes=%d" % (len(RECV), len(STOCK), len(DOCS), len(OPS)))


def report():
    emit_line = "-" * 72
    print(emit_line)
    for text in NOTES[:12]:
        print("  note: " + text)
    for name, detail in FAILS[:80]:
        print("  FAIL %s :: %r" % (name, detail))
    verdict = "PASS" if not FAILS else "FAIL"
    print("RESULT=%s requests=%d assertions=%d failures=%d successful_writes=%d" % (verdict, REQUESTS, CHECKS, len(FAILS), len(OPS)))
    return 0 if not FAILS else 1


def main():
    if len(sys.argv) != 2:
        raise SystemExit("usage: python -B functional.py <binary-path>")
    binary = os.path.abspath(sys.argv[1].replace("/", os.sep))
    if not os.path.isfile(binary):
        raise SystemExit("FATAL: binary not found: " + binary)
    workdir = tempfile.mkdtemp(prefix="depotflow-spec-")
    dbpath = os.path.join(workdir, "ledger.sqlite3")
    proc = None
    try:
        proc = start(binary, dbpath, workdir)
        for section in (section_routes, section_receipts, section_lifecycle, section_conflicts,
                        section_replay, section_invalid, section_events, section_summary):
            print("-- " + section.__name__)
            section()
    finally:
        if proc is not None:
            stop_owned_process(proc)
        if proc is not None and FAILS:
            print("evidence kept: " + workdir + " stderr=" + repr(STDERR[-5:]))
        else:
            remove_workdir(workdir)
    return report()


if __name__ == "__main__":
    sys.exit(main())
