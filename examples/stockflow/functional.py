"""Stockflow 黑盒功能验收（@spec 交付 functional.py）。

依据同目录 README.md 约定，用 Python 标准库做黑盒功能验收，覆盖
正常流程、错误输入、幂等回放、库存守恒及 /events 流水。
并发抢占与重启恢复由 @qa 的 recovery.py 覆盖。

用法：python functional.py <待测程序绝对路径>
自建临时目录，以 --addr 127.0.0.1:0 启动子进程并从其首行标准输出取实际
随机回环端口；只停止本脚本自己启动的子进程。任一断言失败退出非零，
成功时输出断言概况。
"""

import argparse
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
import time

TOKEN_PATTERN = re.compile(r"^[A-Za-z0-9_-]{1,64}$")
FIRST_STDOUT_URL_PATTERN = re.compile(r"^http://127\.0\.0\.1:(\d{1,5})\s*$")
VALID_EVENT_KINDS = ("stock", "reserve", "cancel", "ship")
EVENT_WINDOW_SIZE = 100
STARTUP_TIMEOUT_SECONDS = 20.0
REQUEST_TIMEOUT_SECONDS = 10.0
BODY_PRINT_LIMIT = 240
AREA_NAMES = ("正常流程", "错误输入", "回放", "库存守恒", "流水")


class AcceptanceFailure(Exception):
    """单条验收断言失败，携带定位上下文。"""


def is_plain_int(value):
    """JSON 整数判定：bool 是 int 的子类，必须排除。"""
    return type(value) is int


def is_plain_str(value):
    return type(value) is str


def short_body(raw_body):
    text = raw_body.decode("utf-8", errors="replace")
    if len(text) > BODY_PRINT_LIMIT:
        return text[:BODY_PRINT_LIMIT] + "…"
    return text


class FunctionalHarness:
    """持有子进程、HTTP 通路、预期状态账本与断言计数。"""

    def __init__(self, program_path):
        self.program_path = program_path
        self.work_dir = None
        self.child_process = None
        self.stderr_log_path = None
        self.service_port = None
        self.assertion_counts = {}
        self.successful_mutations = 0
        self.expected_stock = {}
        self.expected_orders = {}
        self.ledger_expectation = []

    def check(self, area, condition, label, detail=""):
        self.assertion_counts[area] = self.assertion_counts.get(area, 0) + 1
        if not condition:
            suffix = ("；现场: " + detail) if detail else ""
            raise AcceptanceFailure("[" + area + "] " + label + suffix)

    def send_request(self, method, path, body_bytes=None, content_type=None):
        connection = http.client.HTTPConnection(
            "127.0.0.1", self.service_port, timeout=REQUEST_TIMEOUT_SECONDS
        )
        try:
            headers = {}
            if content_type is not None:
                headers["Content-Type"] = content_type
            connection.request(method, path, body=body_bytes, headers=headers)
            response = connection.getresponse()
            raw_body = response.read()
            return response.status, raw_body
        finally:
            connection.close()

    def decode_json_object(self, area, method, path, status, raw_body):
        context = method + " " + path + " -> HTTP " + str(status)
        try:
            parsed = json.loads(raw_body.decode("utf-8"))
        except (ValueError, UnicodeDecodeError) as decode_error:
            raise AcceptanceFailure(
                "[" + area + "] " + context + " 响应不是合法 UTF-8 JSON: "
                + str(decode_error) + "；现场: " + short_body(raw_body)
            )
        return parsed

    def expect_success(self, area, method, path, body_object=None,
                       raw_body=None, content_type="application/json"):
        """成功必为 200 且响应为 JSON 对象，返回 (status, parsed)。"""
        if raw_body is None:
            encoded = None if body_object is None else json.dumps(body_object).encode("utf-8")
        else:
            encoded = raw_body
        status, payload = self.send_request(method, path, encoded, content_type)
        context = method + " " + path
        self.check(area, status == 200, context + " 成功应返回 200",
                   "实际 " + str(status) + "；响应体 " + short_body(payload))
        parsed = self.decode_json_object(area, method, path, status, payload)
        self.check(area, isinstance(parsed, dict), context + " 成功响应应为 JSON 对象",
                   "实际类型 " + type(parsed).__name__)
        self.check(area, "error" not in parsed, context + " 成功响应不应含 error 字段",
                   "响应体 " + short_body(payload))
        return status, parsed

    def expect_failure(self, area, method, path, expected_status,
                       body_object=None, raw_body=None, content_type="application/json"):
        """失败必为约定状态码，且响应为非空 error 字符串的 JSON 对象。"""
        if raw_body is None:
            encoded = None if body_object is None else json.dumps(body_object).encode("utf-8")
        else:
            encoded = raw_body
        status, payload = self.send_request(method, path, encoded, content_type)
        context = method + " " + path
        mismatch_detail = "实际 " + str(status)
        if encoded is not None:
            mismatch_detail += "；请求体 " + short_body(encoded)
        mismatch_detail += "；响应体 " + short_body(payload)
        self.check(area, status == expected_status,
                   context + " 应返回 " + str(expected_status), mismatch_detail)
        parsed = self.decode_json_object(area, method, path, status, payload)
        self.check(area, isinstance(parsed, dict), context + " 失败响应应为 JSON 对象",
                   "实际类型 " + type(parsed).__name__ + "；响应体 " + short_body(payload))
        error_text = parsed.get("error")
        self.check(area, is_plain_str(error_text) and error_text != "",
                   context + " 失败响应的 error 应为非空字符串",
                   "实际 error=" + repr(error_text) + "；响应体 " + short_body(payload))
        return status, parsed
    def register_mutation(self, kind, sku, qty, order_id=None, request_key=None):
        """登记一次已验证成功的服务端变更，维护守恒与流水预期账本。"""
        self.successful_mutations += 1
        self.ledger_expectation.append(
            {"key": request_key, "kind": kind, "sku": sku, "qty": qty})
        if kind == "stock":
            entry = self.expected_stock.setdefault(
                sku, {"on_hand": 0, "reserved": 0})
            entry["on_hand"] += qty
        elif kind == "reserve":
            entry = self.expected_stock.setdefault(
                sku, {"on_hand": 0, "reserved": 0})
            entry["reserved"] += qty
            self.expected_orders[order_id] = {
                "sku": sku, "qty": qty, "state": "reserved"}
        elif kind == "cancel":
            order = self.expected_orders[order_id]
            entry = self.expected_stock[order["sku"]]
            entry["reserved"] -= order["qty"]
            order["state"] = "cancelled"
        elif kind == "ship":
            order = self.expected_orders[order_id]
            entry = self.expected_stock[order["sku"]]
            entry["on_hand"] -= order["qty"]
            entry["reserved"] -= order["qty"]
            order["state"] = "shipped"
        else:
            raise AcceptanceFailure("内部错误：未知变更类型 " + kind)

    def fetch_stock_snapshot(self, area, sku):
        """GET /stock/<sku>，断言契约形状并返回三元组。"""
        _, parsed = self.expect_success(area, "GET", "/stock/" + sku)
        for field_name in ("sku", "on_hand", "reserved", "available"):
            self.check(area, field_name in parsed,
                       "GET /stock/" + sku + " 响应应含字段 " + field_name,
                       "实际键 " + ",".join(sorted(parsed)))
        self.check(area, parsed["sku"] == sku,
                   "GET /stock/" + sku + " 的 sku 字段应回显请求值",
                   "实际 " + repr(parsed["sku"]))
        for field_name in ("on_hand", "reserved", "available"):
            self.check(area, is_plain_int(parsed[field_name]),
                       "GET /stock/" + sku + " 的 " + field_name + " 应为整数",
                       "实际 " + repr(parsed[field_name]))
        return (parsed["on_hand"], parsed["reserved"], parsed["available"])

    def verify_conservation(self, sku):
        """库存守恒：读回值 == 账本预期，且 available == on_hand - reserved。"""
        area = "库存守恒"
        expected = self.expected_stock.get(sku, {"on_hand": 0, "reserved": 0})
        on_hand, reserved, available = self.fetch_stock_snapshot(area, sku)
        self.check(area, on_hand == expected["on_hand"],
                   "SKU " + sku + " on_hand 应等于账本预期（入库总数-发货总数）",
                   "实际 " + str(on_hand) + "，预期 " + str(expected["on_hand"]))
        self.check(area, reserved == expected["reserved"],
                   "SKU " + sku + " reserved 应等于账本预期（预占-取消-发货）",
                   "实际 " + str(reserved) + "，预期 " + str(expected["reserved"]))
        self.check(area, available == on_hand - reserved,
                   "SKU " + sku + " available 应恒等于 on_hand - reserved",
                   "实际 available=" + str(available) + "，on_hand=" + str(on_hand)
                   + "，reserved=" + str(reserved))
        self.check(area, on_hand >= 0 and reserved >= 0 and available >= 0,
                   "SKU " + sku + " 库存三元组均不应为负",
                   "on_hand=" + str(on_hand) + "，reserved=" + str(reserved)
                   + "，available=" + str(available))
        self.check(area, reserved <= on_hand,
                   "SKU " + sku + " reserved 不应超过 on_hand",
                   "reserved=" + str(reserved) + "，on_hand=" + str(on_hand))

    def fetch_order_snapshot(self, area, order_id):
        """GET /orders/<id>，断言契约形状并返回四元组。"""
        _, parsed = self.expect_success(area, "GET", "/orders/" + order_id)
        for field_name in ("id", "sku", "qty", "state"):
            self.check(area, field_name in parsed,
                       "GET /orders/" + order_id + " 响应应含字段 " + field_name,
                       "实际键 " + ",".join(sorted(parsed)))
        self.check(area, parsed["id"] == order_id,
                   "GET /orders/" + order_id + " 的 id 字段应回显请求值",
                   "实际 " + repr(parsed["id"]))
        self.check(area, is_plain_int(parsed["qty"]),
                   "GET /orders/" + order_id + " 的 qty 应为整数",
                   "实际 " + repr(parsed["qty"]))
        return parsed

    def verify_order(self, area, order_id):
        """订单读回值 == 账本预期；终态订单必须落在 cancelled/shipped。"""
        expected = self.expected_orders[order_id]
        parsed = self.fetch_order_snapshot(area, order_id)
        self.check(area, parsed["sku"] == expected["sku"],
                   "订单 " + order_id + " sku 应与账本一致",
                   "实际 " + repr(parsed["sku"]) + "，预期 " + repr(expected["sku"]))
        self.check(area, parsed["qty"] == expected["qty"],
                   "订单 " + order_id + " qty 应与账本一致",
                   "实际 " + repr(parsed["qty"]) + "，预期 " + repr(expected["qty"]))
        self.check(area, parsed["state"] == expected["state"],
                   "订单 " + order_id + " state 应为 " + expected["state"],
                   "实际 " + repr(parsed["state"]))
        if expected["state"] in ("cancelled", "shipped"):
            self.check(area, parsed["state"] in ("cancelled", "shipped"),
                       "订单 " + order_id + " 终态应为 cancelled 或 shipped",
                       "实际 " + repr(parsed["state"]))

    def fetch_events_payload(self, area):
        """GET /events，断言 count 为整数、events 为列表并返回。"""
        _, parsed = self.expect_success(area, "GET", "/events")
        for field_name in ("count", "events"):
            self.check(area, field_name in parsed,
                       "GET /events 响应应含字段 " + field_name,
                       "实际键 " + ",".join(sorted(parsed)))
        self.check(area, is_plain_int(parsed["count"]),
                   "GET /events 的 count 应为整数", "实际 " + repr(parsed["count"]))
        self.check(area, isinstance(parsed["events"], list),
                   "GET /events 的 events 应为列表",
                   "实际类型 " + type(parsed["events"]).__name__)
        return parsed

    def fetch_event_count(self, area):
        return self.fetch_events_payload(area)["count"]

    def expect_failure_without_state_change(self, area, method, path,
                                            expected_status, watch_skus,
                                            watch_orders=(), body_object=None,
                                            raw_body=None,
                                            content_type="application/json"):
        """未成功的操作不改变任何业务数据：前后快照必须逐项相等。"""
        before_stock = {sku: self.fetch_stock_snapshot(area, sku)
                        for sku in watch_skus}
        before_orders = {order_id: self.fetch_order_snapshot(area, order_id)
                         for order_id in watch_orders}
        before_count = self.fetch_event_count(area)
        self.expect_failure(area, method, path, expected_status,
                            body_object=body_object, raw_body=raw_body,
                            content_type=content_type)
        after_count = self.fetch_event_count(area)
        self.check(area, after_count == before_count,
                   "被拒请求 " + method + " " + path + " 不应改变流水总数",
                   "前 " + str(before_count) + "，后 " + str(after_count))
        for sku in watch_skus:
            after_stock = self.fetch_stock_snapshot(area, sku)
            self.check(area, after_stock == before_stock[sku],
                       "被拒请求 " + method + " " + path + " 不应改变 SKU " + sku + " 库存",
                       "前 " + str(before_stock[sku]) + "，后 " + str(after_stock))
        for order_id in watch_orders:
            after_order = self.fetch_order_snapshot(area, order_id)
            self.check(area, after_order == before_orders[order_id],
                       "被拒请求 " + method + " " + path + " 不应改变订单 " + order_id,
                       "前 " + repr(before_orders[order_id]) + "，后 " + repr(after_order))
    def start_child_service(self):
        """自建临时目录，启动子进程，解析首行 URL，等待 /health 就绪。"""
        self.work_dir = tempfile.mkdtemp(prefix="stockflow-functional-")
        self.stderr_log_path = os.path.join(self.work_dir, "child_stderr.log")
        launch_command = [
            self.program_path,
            "--addr", "127.0.0.1:0",
            "--db", "store.db",
        ]
        stderr_log = open(self.stderr_log_path, "wb")
        try:
            self.child_process = subprocess.Popen(
                launch_command,
                cwd=self.work_dir,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=stderr_log,
            )
        finally:
            stderr_log.close()
        first_line = self.read_first_stdout_line()
        matched = FIRST_STDOUT_URL_PATTERN.match(first_line)
        self.check("正常流程", matched is not None,
                   "首行标准输出必须是形如 http://127.0.0.1:<端口> 的实际地址",
                   "实际首行 " + repr(first_line))
        port_number = int(matched.group(1))
        self.check("正常流程", 1 <= port_number <= 65535,
                   "首行标准输出报告的端口必须在合法范围",
                   "实际 " + str(port_number))
        self.service_port = port_number
        self.wait_until_healthy()

    def read_first_stdout_line(self):
        line_result = queue.Queue()
        reader_thread = threading.Thread(
            target=drain_first_line,
            args=(self.child_process.stdout, line_result),
            daemon=True,
        )
        reader_thread.start()
        reader_thread.join(STARTUP_TIMEOUT_SECONDS)
        if line_result.empty():
            raise AcceptanceFailure(
                "[正常流程] 子进程在 " + str(STARTUP_TIMEOUT_SECONDS)
                + " 秒内没有输出首行标准输出（进程存活="
                + str(self.child_process.poll() is None) + "）")
        raw_line = line_result.get()
        if not raw_line:
            raise AcceptanceFailure("[正常流程] 子进程标准输出为空即退出，见 "
                                    + str(self.stderr_log_path))
        return raw_line.decode("utf-8", errors="replace").strip()

    def wait_until_healthy(self):
        deadline = time.monotonic() + STARTUP_TIMEOUT_SECONDS
        last_error = None
        while time.monotonic() < deadline:
            if self.child_process.poll() is not None:
                raise AcceptanceFailure("[正常流程] 服务在就绪前退出，退出码 "
                                        + str(self.child_process.returncode)
                                        + "，stderr 见 " + str(self.stderr_log_path))
            try:
                status, payload = self.send_request("GET", "/health")
            except (OSError, http.client.HTTPException) as io_error:
                last_error = io_error
                time.sleep(0.1)
                continue
            if status == 200:
                parsed = self.decode_json_object("正常流程", "GET", "/health",
                                                status, payload)
                self.check("正常流程", isinstance(parsed, dict) and parsed.get("ok") is True,
                           "GET /health 成功响应应为 {\"ok\": true}",
                           "实际 " + short_body(payload))
                return
            last_error = "HTTP " + str(status) + " " + short_body(payload)
            time.sleep(0.1)
        raise AcceptanceFailure("[正常流程] /health 在 " + str(STARTUP_TIMEOUT_SECONDS)
                                + " 秒内未就绪，最后观察: " + str(last_error))

    def stop_child_service(self):
        """只停止本脚本自己启动的那个子进程，不触碰其它进程。"""
        child = self.child_process
        if child is None or child.poll() is not None:
            return
        child.terminate()
        try:
            child.wait(10)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait(10)

    def cleanup_work_dir(self):
        if self.work_dir is None:
            return
        for _attempt_index in range(10):
            shutil.rmtree(self.work_dir, ignore_errors=True)
            if not os.path.exists(self.work_dir):
                return
            time.sleep(0.2)


def drain_first_line(stdout_stream, result_box):
    result_box.put(stdout_stream.readline())


def do_stock_in(harness, area, sku, request_key, qty):
    """一次合法入库：断言成功响应、登记账本、核对守恒。"""
    _, parsed = harness.expect_success(
        area, "POST", "/stock",
        {"key": request_key, "sku": sku, "qty": qty})
    harness.check(area, parsed.get("sku") == sku,
                  "POST /stock 响应应回显入库商品的库存（含 sku 字段）",
                  "实际键 " + ",".join(sorted(parsed)))
    harness.register_mutation("stock", sku, qty, request_key=request_key)
    harness.verify_conservation(sku)
    return parsed


def do_reserve(harness, area, order_id, sku, qty, request_key):
    """一次合法预占：断言成功响应、登记账本、核对订单与守恒。"""
    _, parsed = harness.expect_success(
        area, "POST", "/orders",
        {"key": request_key, "id": order_id, "sku": sku, "qty": qty})
    harness.check(area, parsed.get("id") == order_id,
                  "POST /orders 响应应返回该订单（含 id 字段）",
                  "实际键 " + ",".join(sorted(parsed)))
    harness.register_mutation("reserve", sku, qty, order_id=order_id,
                              request_key=request_key)
    harness.verify_order(area, order_id)
    harness.verify_conservation(sku)
    return parsed


def do_cancel(harness, area, order_id, request_key):
    """一次合法取消：断言成功响应、登记账本、核对终态与守恒。"""
    sku = harness.expected_orders[order_id]["sku"]
    _, parsed = harness.expect_success(
        area, "POST", "/orders/" + order_id + "/cancel", {"key": request_key})
    harness.check(area, parsed.get("id") == order_id,
                  "POST /orders/" + order_id + "/cancel 响应应返回该订单",
                  "实际键 " + ",".join(sorted(parsed)))
    harness.register_mutation("cancel", sku,
                              harness.expected_orders[order_id]["qty"],
                              order_id=order_id, request_key=request_key)
    harness.verify_order(area, order_id)
    harness.verify_conservation(sku)
    return parsed


def do_ship(harness, area, order_id, request_key):
    """一次合法发货：断言成功响应、登记账本、核对终态与守恒。"""
    sku = harness.expected_orders[order_id]["sku"]
    _, parsed = harness.expect_success(
        area, "POST", "/orders/" + order_id + "/ship", {"key": request_key})
    harness.check(area, parsed.get("id") == order_id,
                  "POST /orders/" + order_id + "/ship 响应应返回该订单",
                  "实际键 " + ",".join(sorted(parsed)))
    harness.register_mutation("ship", sku,
                              harness.expected_orders[order_id]["qty"],
                              order_id=order_id, request_key=request_key)
    harness.verify_order(area, order_id)
    harness.verify_conservation(sku)
    return parsed


def verify_ledger_against_expectation(harness, area):
    """流水核对：count==成功变更总数；最近100条封顶；seq 递增；逐项与账本吻合。"""
    payload = harness.fetch_events_payload(area)
    events = payload["events"]
    count = payload["count"]
    expectation = harness.ledger_expectation
    harness.check(area, count == harness.successful_mutations,
                  "GET /events 的 count 应等于全部成功变更数",
                  "count=" + str(count) + "，账本=" + str(harness.successful_mutations))
    harness.check(area, count == len(expectation),
                  "成功变更计数与流水预期账本应一致（内部核对）",
                  "计数=" + str(count) + "，账本=" + str(len(expectation)))
    harness.check(area, len(events) == min(count, EVENT_WINDOW_SIZE),
                  "events 应为按递增序号的最近 " + str(EVENT_WINDOW_SIZE) + " 条",
                  "实际长度 " + str(len(events)) + "，count=" + str(count))
    if count > EVENT_WINDOW_SIZE:
        harness.check(area, len(events) == EVENT_WINDOW_SIZE,
                      "变更数超过窗口时 events 长度应恰好为 " + str(EVENT_WINDOW_SIZE),
                      "实际 " + str(len(events)))
    previous_seq = None
    for event_index, event in enumerate(events):
        harness.check(area, isinstance(event, dict),
                      "流水第 " + str(event_index) + " 项应为 JSON 对象",
                      "实际类型 " + type(event).__name__)
        for field_name in ("seq", "key", "kind", "sku", "qty"):
            harness.check(area, field_name in event,
                          "流水第 " + str(event_index) + " 项应含字段 " + field_name,
                          "实际键 " + ",".join(sorted(event)))
        seq_value = event["seq"]
        harness.check(area, is_plain_int(seq_value),
                      "流水第 " + str(event_index) + " 项 seq 应为整数",
                      "实际 " + repr(seq_value))
        harness.check(area, previous_seq is None or seq_value > previous_seq,
                      "流水 seq 应严格递增",
                      "第 " + str(event_index) + " 项 seq=" + str(seq_value)
                      + "，前一项 seq=" + str(previous_seq))
        previous_seq = seq_value
        harness.check(area, event["kind"] in VALID_EVENT_KINDS,
                      "流水第 " + str(event_index) + " 项 kind 应在 stock/reserve/cancel/ship 内",
                      "实际 " + repr(event["kind"]))
        harness.check(area, is_plain_str(event["key"]) and TOKEN_PATTERN.match(event["key"]),
                      "流水第 " + str(event_index) + " 项 key 应为合法请求键",
                      "实际 " + repr(event["key"]))
        harness.check(area, is_plain_str(event["sku"]) and TOKEN_PATTERN.match(event["sku"]),
                      "流水第 " + str(event_index) + " 项 sku 应为合法键字符集",
                      "实际 " + repr(event["sku"]))
        harness.check(area, is_plain_int(event["qty"]),
                      "流水第 " + str(event_index) + " 项 qty 应为整数",
                      "实际 " + repr(event["qty"]))
    visible_expectation = expectation[len(expectation) - len(events):]
    for event_index, (event, entry) in enumerate(zip(events, visible_expectation)):
        harness.check(area, event["key"] == entry["key"],
                      "流水第 " + str(event_index) + " 项 key 应与账本吻合",
                      "实际 " + repr(event["key"]) + "，预期 " + repr(entry["key"]))
        harness.check(area, event["kind"] == entry["kind"],
                      "流水第 " + str(event_index) + " 项 kind 应与账本吻合",
                      "实际 " + repr(event["kind"]) + "，预期 " + repr(entry["kind"]))
        harness.check(area, event["sku"] == entry["sku"],
                      "流水第 " + str(event_index) + " 项 sku 应与账本吻合",
                      "实际 " + repr(event["sku"]) + "，预期 " + repr(entry["sku"]))
        if entry["kind"] in ("stock", "reserve"):
            harness.check(area, event["qty"] == entry["qty"],
                          "流水第 " + str(event_index) + " 项 qty 应等于该次变更的请求数量",
                          "实际 " + repr(event["qty"]) + "，预期 " + repr(entry["qty"]))
def run_normal_flow(harness):
    """正常流程（第 29 行顺序）：先 10 件入库、4 件预占和取消，之后才验证发货。"""
    area = "正常流程"
    sku_normal = "NF-SKU-A"
    do_stock_in(harness, area, sku_normal, "nf-stock-10", 10)
    harness.check(area, harness.fetch_stock_snapshot(area, sku_normal) == (10, 0, 10),
                  "10 件入库后应为 on_hand=10, reserved=0, available=10",
                  "实际 " + str(harness.fetch_stock_snapshot(area, sku_normal)))
    do_reserve(harness, area, "NF-ORD-1", sku_normal, 4, "nf-reserve-4")
    harness.check(area, harness.fetch_stock_snapshot(area, sku_normal) == (10, 4, 6),
                  "预占 4 件后应为 on_hand=10, reserved=4, available=6",
                  "实际 " + str(harness.fetch_stock_snapshot(area, sku_normal)))
    do_cancel(harness, area, "NF-ORD-1", "nf-cancel-1")
    harness.check(area, harness.fetch_stock_snapshot(area, sku_normal) == (10, 0, 10),
                  "取消后预占应全部释放：on_hand=10, reserved=0, available=10",
                  "实际 " + str(harness.fetch_stock_snapshot(area, sku_normal)))
    # —— 取消验证完成后，才进入发货验证 ——
    do_reserve(harness, area, "NF-ORD-2", sku_normal, 3, "nf-reserve-3")
    do_ship(harness, area, "NF-ORD-2", "nf-ship-3")
    harness.check(area, harness.fetch_stock_snapshot(area, sku_normal) == (7, 0, 7),
                  "发货 3 件后应实物与预占同扣：on_hand=7, reserved=0, available=7",
                  "实际 " + str(harness.fetch_stock_snapshot(area, sku_normal)))
    ledger_area = "流水"
    verify_ledger_against_expectation(harness, ledger_area)
    payload = harness.fetch_events_payload(ledger_area)
    kinds_sequence = [event["kind"] for event in payload["events"]]
    harness.check(ledger_area,
                  kinds_sequence == ["stock", "reserve", "cancel", "reserve", "ship"],
                  "正常流程五步应恰好按序产生 stock/reserve/cancel/reserve/ship 流水",
                  "实际 " + str(kinds_sequence))
    keys_sequence = [event["key"] for event in payload["events"]]
    harness.check(ledger_area,
                  keys_sequence == ["nf-stock-10", "nf-reserve-4", "nf-cancel-1",
                                    "nf-reserve-3", "nf-ship-3"],
                  "正常流程五条流水的请求键应与实际提交一一对应",
                  "实际 " + str(keys_sequence))


def run_error_inputs(harness):
    """错误输入：400/404/405/409 全谱，每个被拒请求都必须业务数据零变化。"""
    area = "错误输入"
    sku_error = "ERR-SKU-B"
    sku_multi = "ERR-SKU-C"
    do_stock_in(harness, area, sku_error, "err-seed-stock", 100)
    do_reserve(harness, area, "ERR-ORD-1", sku_error, 5, "err-seed-reserve")
    do_reserve(harness, area, "ERR-ORD-2", sku_error, 2, "err-seed-reserve-2")
    do_cancel(harness, area, "ERR-ORD-2", "err-seed-cancel-2")
    do_reserve(harness, area, "ERR-ORD-3", sku_error, 2, "err-seed-reserve-3")
    do_ship(harness, area, "ERR-ORD-3", "err-seed-ship-3")
    watch_skus = (sku_error,)
    watch_orders = ("ERR-ORD-1",)

    bad_stock_bodies = [
        {"key": "err-miss-qty", "sku": sku_error},
        {"sku": sku_error, "qty": 1},
        {"key": "err-miss-sku", "qty": 1},
        {"key": "", "sku": sku_error, "qty": 1},
        {"key": "k" * 65, "sku": sku_error, "qty": 1},
        {"key": "bad key", "sku": sku_error, "qty": 1},
        {"key": "库存键", "sku": sku_error, "qty": 1},
        {"key": "bad.key", "sku": sku_error, "qty": 1},
        {"key": "err-qty-0", "sku": sku_error, "qty": 0},
        {"key": "err-qty-neg", "sku": sku_error, "qty": -5},
        {"key": "err-qty-maxp", "sku": sku_error, "qty": 1000001},
        {"key": "err-qty-frac", "sku": sku_error, "qty": 1.5},
        {"key": "err-qty-str", "sku": sku_error, "qty": "10"},
        {"key": "err-qty-bool", "sku": sku_error, "qty": True},
        {"key": "err-sku-empty", "sku": "", "qty": 1},
        {"key": "err-sku-space", "sku": "SKU B", "qty": 1},
        {"key": "err-sku-long", "sku": "s" * 65, "qty": 1},
        {"key": "err-unknown-field", "sku": sku_error, "qty": 1, "remark": "nope"},
    ]
    for bad_stock_body in bad_stock_bodies:
        harness.expect_failure_without_state_change(
            area, "POST", "/stock", 400, watch_skus, watch_orders,
            body_object=bad_stock_body)

    multipart_body = (
        "--functionalBoundary7139\r\n"
        "Content-Disposition: form-data; name=\"payload\"\r\n\r\n"
        "{\"key\":\"err-multipart\",\"sku\":\"" + sku_error + "\",\"qty\":5}\r\n"
        "--functionalBoundary7139--\r\n"
    ).encode("utf-8")
    harness.expect_failure_without_state_change(
        area, "POST", "/stock", 400, watch_skus, watch_orders,
        raw_body=multipart_body, content_type='multipart/form-data; boundary="functionalBoundary7139"')
    harness.expect_failure_without_state_change(
        area, "POST", "/stock", 400, watch_skus, watch_orders,
        raw_body=("{\"key\":\"err-multiseg-a\",\"sku\":\"" + sku_error
                  + "\",\"qty\":1}{\"key\":\"err-multiseg-b\",\"sku\":\""
                  + sku_error + "\",\"qty\":2}").encode("utf-8"))
    harness.expect_failure_without_state_change(
        area, "POST", "/stock", 400, watch_skus, watch_orders,
        raw_body=b"this is not json", content_type="application/json")
    harness.expect_failure_without_state_change(
        area, "POST", "/stock", 400, watch_skus, watch_orders,
        raw_body=b"", content_type="application/json")

    bad_order_bodies = [
        {"key": "err-ord-miss-id", "sku": sku_error, "qty": 1},
        {"id": "ERR-ORD-X", "sku": sku_error, "qty": 1},
        {"key": "err-ord-miss-sku", "id": "ERR-ORD-X", "qty": 1},
        {"key": "err-ord-miss-qty", "id": "ERR-ORD-X", "sku": sku_error},
        {"key": "err-ord-bad-id", "id": "ERR/ORD", "sku": sku_error, "qty": 1},
        {"key": "err-ord-long-id", "id": "o" * 65, "sku": sku_error, "qty": 1},
        {"key": "err-ord-qty-0", "id": "ERR-ORD-X", "sku": sku_error, "qty": 0},
        {"key": "err-ord-unknown", "id": "ERR-ORD-X", "sku": sku_error, "qty": 1,
         "note": "x"},
    ]
    for bad_order_body in bad_order_bodies:
        harness.expect_failure_without_state_change(
            area, "POST", "/orders", 400, watch_skus, watch_orders,
            body_object=bad_order_body)
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-1/cancel", 400, watch_skus, watch_orders,
        body_object={})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-1/cancel", 400, watch_skus, watch_orders,
        body_object={"notKey": "err-typo-key"})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-1/ship", 400, watch_skus, watch_orders,
        body_object={"key": "err-ship-extra", "junk": 1})

    harness.expect_failure_without_state_change(
        area, "GET", "/stock/ZZ-NO-SUCH-SKU", 404, watch_skus, watch_orders)
    harness.expect_failure_without_state_change(
        area, "GET", "/orders/ZZ-NO-SUCH-ORDER", 404, watch_skus, watch_orders)
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ZZ-NO-SUCH-ORDER/cancel", 404, watch_skus, watch_orders,
        body_object={"key": "err-404-cancel"})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ZZ-NO-SUCH-ORDER/ship", 404, watch_skus, watch_orders,
        body_object={"key": "err-404-ship"})

    harness.expect_failure_without_state_change(
        area, "POST", "/health", 405, watch_skus, watch_orders, body_object={})
    harness.expect_failure_without_state_change(
        area, "DELETE", "/health", 405, watch_skus, watch_orders)
    harness.expect_failure_without_state_change(
        area, "PUT", "/orders/ERR-ORD-1", 405, watch_skus, watch_orders,
        body_object={"key": "err-405-put"})
    harness.expect_failure_without_state_change(
        area, "POST", "/events", 405, watch_skus, watch_orders, body_object={})

    harness.expect_failure_without_state_change(
        area, "POST", "/orders", 409, watch_skus, watch_orders,
        body_object={"key": "err-oversell", "id": "ERR-ORD-9", "sku": sku_error,
                     "qty": 1000000})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders", 409, watch_skus, watch_orders,
        body_object={"key": "err-dup-id", "id": "ERR-ORD-1", "sku": sku_multi,
                     "qty": 1})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders", 409, watch_skus, watch_orders,
        body_object={"key": "err-seed-stock", "id": "ERR-ORD-10", "sku": sku_error,
                     "qty": 1})
    harness.expect_failure_without_state_change(
        area, "POST", "/stock", 409, watch_skus, watch_orders,
        body_object={"key": "err-seed-stock", "sku": sku_error, "qty": 55})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-2/ship", 409, watch_skus, watch_orders,
        body_object={"key": "err-cancelled-ship"})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-2/cancel", 409, watch_skus, watch_orders,
        body_object={"key": "err-cancelled-recancel"})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-3/cancel", 409, watch_skus, watch_orders,
        body_object={"key": "err-shipped-cancel"})
    harness.expect_failure_without_state_change(
        area, "POST", "/orders/ERR-ORD-3/ship", 409, watch_skus, watch_orders,
        body_object={"key": "err-shipped-reship"})

    do_stock_in(harness, area, sku_error, "err-legal-" + "k" * 50 + "_END", 1)
    do_stock_in(harness, area, sku_multi, "err-legal-bound", 1000000)
    do_reserve(harness, area, "1", sku_error, 1, "x")
    harness.check(area, harness.fetch_event_count(area) == harness.successful_mutations,
                  "整段错误输入后流水总数应仍等于成功变更数（被拒请求零入账）",
                  "count=" + str(harness.fetch_event_count(area))
                  + "，成功变更=" + str(harness.successful_mutations))
    harness.verify_conservation(sku_error)
    harness.verify_conservation(sku_multi)
def run_replay(harness):
    """幂等回放：相同 key + 相同语义返回第一次成功响应，不改状态、不加流水。"""
    area = "回放"
    sku_replay = "RP-SKU-D"
    stock_body = {"key": "rp-stock-5", "sku": sku_replay, "qty": 5}
    reserve_body = {"key": "rp-reserve-2", "id": "RP-ORD-1", "sku": sku_replay, "qty": 2}
    cancel_body = {"key": "rp-cancel-1"}
    first_stock = do_stock_in(harness, area, sku_replay, stock_body["key"], 5)
    first_reserve = do_reserve(harness, area, "RP-ORD-1", sku_replay, 2,
                               reserve_body["key"])
    reserve_ship_body = {"key": "rp-reserve-3", "id": "RP-ORD-2",
                         "sku": sku_replay, "qty": 3}
    do_reserve(harness, area, "RP-ORD-2", sku_replay, 3, reserve_ship_body["key"])
    ship_body = {"key": "rp-ship-3"}
    first_ship = do_ship(harness, area, "RP-ORD-2", ship_body["key"])
    first_cancel = do_cancel(harness, area, "RP-ORD-1", cancel_body["key"])
    harness.check(area,
                  harness.fetch_order_snapshot(area, "RP-ORD-1")["state"] == "cancelled",
                  "回放前置：RP-ORD-1 此刻必须已处于 cancelled 终态",
                  "实际 " + str(harness.fetch_order_snapshot(area, "RP-ORD-1")))
    count_before = harness.fetch_event_count(area)
    stock_before = harness.fetch_stock_snapshot(area, sku_replay)

    _, replay_stock = harness.expect_success(area, "POST", "/stock", stock_body)
    harness.check(area, replay_stock == first_stock,
                  "回放首次入库应逐字段返回第一次成功的响应",
                  "回放 " + str(replay_stock) + "，首次 " + str(first_stock))
    _, replay_reserve = harness.expect_success(area, "POST", "/orders", reserve_body)
    harness.check(area, replay_reserve == first_reserve,
                  "状态已转为 cancelled 后回放首次预占，仍须返回第一次成功的响应",
                  "回放 " + str(replay_reserve) + "，首次 " + str(first_reserve))
    harness.check(area,
                  harness.fetch_order_snapshot(area, "RP-ORD-1")["state"] == "cancelled",
                  "回放预占不得复活或改写订单终态，GET 应仍为 cancelled",
                  "实际 " + str(harness.fetch_order_snapshot(area, "RP-ORD-1")))
    _, replay_cancel = harness.expect_success(
        area, "POST", "/orders/RP-ORD-1/cancel", cancel_body)
    harness.check(area, replay_cancel == first_cancel,
                  "回放取消应逐字段返回第一次成功的响应",
                  "回放 " + str(replay_cancel) + "，首次 " + str(first_cancel))
    _, replay_ship = harness.expect_success(
        area, "POST", "/orders/RP-ORD-2/ship", ship_body)
    harness.check(area, replay_ship == first_ship,
                  "回放发货应逐字段返回第一次成功的响应",
                  "回放 " + str(replay_ship) + "，首次 " + str(first_ship))

    stock_after = harness.fetch_stock_snapshot(area, sku_replay)
    harness.check(area, stock_after == stock_before,
                  "四轮回放不得重复加库存或重复改动预占",
                  "前 " + str(stock_before) + "，后 " + str(stock_after))
    count_after = harness.fetch_event_count(area)
    harness.check(area, count_after == count_before,
                  "四轮回放不得重复产生流水",
                  "前 " + str(count_before) + "，后 " + str(count_after))
    payload = harness.fetch_events_payload(area)
    replay_keys = {"rp-stock-5", "rp-reserve-2", "rp-cancel-1", "rp-ship-3"}
    key_tally = {}
    for event in payload["events"]:
        key_tally[event["key"]] = key_tally.get(event["key"], 0) + 1
    for replay_key in sorted(replay_keys):
        harness.check(area, key_tally.get(replay_key, 0) <= 1,
                      "回放涉及的请求键 " + replay_key + " 在流水窗口内至多出现一次",
                      "实际出现 " + str(key_tally.get(replay_key, 0)) + " 次")
    harness.verify_conservation(sku_replay)
    harness.check(area,
                  harness.successful_mutations == len(harness.ledger_expectation),
                  "回放轮内部账本与成功变更计数应保持一致（内部核对）",
                  "计数=" + str(harness.successful_mutations)
                  + "，账本=" + str(len(harness.ledger_expectation)))


def run_ledger(harness):
    """流水窗口：灌入足量变更越过 100 条，核对按递增序号返回最近 100 条。"""
    area = "流水"
    sku_ledger = "LG-SKU-E"
    flood_keys = ["lg-flood-" + str(step_index).zfill(3)
                  for step_index in range(EVENT_WINDOW_SIZE)]
    for flood_index, flood_key in enumerate(flood_keys):
        do_stock_in(harness, area, sku_ledger, flood_key, 1)
        harness.check(area,
                      len(harness.ledger_expectation) == harness.successful_mutations,
                      "灌入第 " + str(flood_index + 1) + " 笔后账本长度应与成功变更计数同步",
                      "账本=" + str(len(harness.ledger_expectation))
                      + "，成功变更=" + str(harness.successful_mutations))
    harness.check(area, harness.successful_mutations > EVENT_WINDOW_SIZE,
                  "灌入后成功变更总数应越过 100 条窗口，使截断可验证",
                  "实际 " + str(harness.successful_mutations))
    payload = harness.fetch_events_payload(area)
    seq_values = [event["seq"] for event in payload["events"]]
    harness.check(area, len(payload["events"]) == EVENT_WINDOW_SIZE,
                  "超过 100 条变更后 events 必须恰好返回最近 " + str(EVENT_WINDOW_SIZE) + " 条",
                  "实际 " + str(len(payload["events"])))
    harness.check(area, seq_values == sorted(seq_values),
                  "流水窗口必须按递增序号返回", "实际 " + str(seq_values[:5]) + "…")
    harness.check(area, payload["events"][-1]["key"] == flood_keys[-1],
                  "流水最后一条必须是对应最后一次成功变更",
                  "实际 " + repr(payload["events"][-1]["key"])
                  + "，预期 " + repr(flood_keys[-1]))
    harness.check(area, payload["events"][0]["key"] == flood_keys[0],
                  "变更总数恰好越过窗口边界时，第一条应落在灌入序列起点附近",
                  "实际 " + repr(payload["events"][0]["key"]))
    verify_ledger_against_expectation(harness, area)


def main(argv):
    parser = argparse.ArgumentParser(
        prog="functional.py",
        description="Stockflow 黑盒功能验收（正常流程/错误输入/回放/库存守恒/流水）")
    parser.add_argument("program_path", help="待测 Stockflow 程序绝对路径")
    parsed_args = parser.parse_args(argv[1:])
    program_path = parsed_args.program_path
    if not os.path.isabs(program_path):
        print("用法错误：待测程序路径必须是绝对路径：" + program_path, file=sys.stderr)
        return 2
    if not os.path.isfile(program_path):
        print("找不到待测程序文件：" + program_path, file=sys.stderr)
        return 2
    harness = FunctionalHarness(program_path)
    exit_code = 0
    try:
        harness.start_child_service()
        run_normal_flow(harness)
        run_error_inputs(harness)
        run_replay(harness)
        run_ledger(harness)
    except AcceptanceFailure as failure:
        print("验收失败: " + str(failure), file=sys.stderr)
        if harness.stderr_log_path is not None:
            print("子进程 stderr 日志: " + harness.stderr_log_path, file=sys.stderr)
        exit_code = 1
    except (OSError, http.client.HTTPException) as io_error:
        print("与服务进程交互失败: " + repr(io_error), file=sys.stderr)
        exit_code = 1
    finally:
        harness.stop_child_service()
        harness.cleanup_work_dir()
    if exit_code == 0:
        print("Stockflow 功能验收全部通过。断言概况：")
        total_assertions = 0
        for area_name in AREA_NAMES:
            area_count = harness.assertion_counts.get(area_name, 0)
            total_assertions += area_count
            print("  " + area_name + ": " + str(area_count) + " 条断言")
        print("  合计 " + str(total_assertions) + " 条断言，"
              + str(harness.successful_mutations) + " 次成功业务变更（由本套件逐一登记核对）")
    return exit_code


if __name__ == "__main__":
    sys.exit(main(sys.argv))
