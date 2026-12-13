#!/usr/bin/env python3
"""Capacity-only SQLite simulation using the mail schema from internal/team/mail.go.

This uses integer simulated time and is not a real-time or production-throughput test.
"""

from __future__ import annotations

import argparse
import collections
import hashlib
import os
import re
import shutil
import sqlite3
import sys
import tempfile
import time
from pathlib import Path


DAY_SECONDS = 86_400
RECEIPT_TTL_SECONDS = 48 * 60 * 60 + 300
CONSUME_DELAY_SECONDS = 60 * 60
BODY = "x" * 2048
BATCH_SIZE = 2000
MIN_FREE_BYTES = 8 * 1024**3
PROJECT_ID = "7a6b29a4-48d4-4c86-b60d-427b5e04a866"
BASE_TIME = 1_800_000_000

INSERT_SQL = """
INSERT INTO mail_messages (
    id,project,seq,sender_id,target_id,request_id,target_address,route,digest,
    text,ref,state,created_at,updated_at,claim_until,consumed_at,expires_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
"""


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--days", type=int, default=30, help="simulated days (1..30)")
    parser.add_argument(
        "--per-day", type=int, default=156_000, help="messages per day (1..156000)"
    )
    parser.add_argument("--root", required=True, help="existing directory for the private temporary run")
    args = parser.parse_args()
    if not 1 <= args.days <= 30:
        parser.error("--days must be in 1..30")
    if not 1 <= args.per_day <= 156_000:
        parser.error("--per-day must be in 1..156000")
    return args


def uuid_text(value: int) -> str:
    # Deterministic RFC 4122-shaped IDs avoid UUID generation dominating the run.
    return f"{value & 0xFFFFFFFF:08x}-0000-4000-8000-{value & 0xFFFFFFFFFFFF:012x}"


def read_mail_schema() -> str:
    source_path = Path(__file__).resolve().parents[1] / "internal" / "team" / "mail.go"
    try:
        source = source_path.read_text(encoding="utf-8")
    except OSError as exc:
        raise RuntimeError(f"cannot read mail schema source {source_path}: {exc}") from exc
    init_start = source.find("func initMail(")
    raw_start = source.find("db.Exec(`", init_start)
    raw_end = source.find("`)", raw_start + len("db.Exec(`"))
    if init_start < 0 or raw_start < 0 or raw_end < 0:
        raise RuntimeError(f"cannot locate initMail SQL in {source_path}")
    sql = source[raw_start + len("db.Exec(`") : raw_end].strip()
    required = (
        "CREATE TABLE IF NOT EXISTS mail_messages",
        "CREATE INDEX IF NOT EXISTS mail_recipient_queue",
        "CREATE INDEX IF NOT EXISTS mail_recipient_page",
        "CREATE INDEX IF NOT EXISTS mail_sender_page",
        "CREATE INDEX IF NOT EXISTS mail_expiry",
        "CREATE INDEX IF NOT EXISTS mail_claim_expiry",
        "CREATE TABLE IF NOT EXISTS mail_stats",
        "CREATE TABLE IF NOT EXISTS member_mail_stats",
    )
    if not all(fragment in sql for fragment in required):
        raise RuntimeError(f"initMail SQL in {source_path} is incomplete or changed shape")
    return sql


def created_time(index: int, per_day: int) -> int:
    return BASE_TIME + index * DAY_SECONDS // per_day


def consume_due(
    db: sqlite3.Connection,
    pending: collections.deque[tuple[int, int]],
    consumed_seq: int,
    now: int,
) -> int:
    cutoff = now - CONSUME_DELAY_SECONDS
    due_seq = consumed_seq
    while pending and pending[0][1] <= cutoff:
        due_seq = pending.popleft()[0]
    if due_seq <= consumed_seq:
        return consumed_seq

    recipients = db.execute(
        "SELECT target_id,COUNT(*) FROM mail_messages "
        "WHERE project=? AND seq>? AND seq<=? GROUP BY target_id",
        (PROJECT_ID, consumed_seq, due_seq),
    ).fetchall()
    changed = db.execute(
        "UPDATE mail_messages SET state=CASE WHEN state='ACKED' THEN state ELSE 'ACKED' END, "
        "text='',consumed_at=?,expires_at=?,claim_until=0,updated_at=? "
        "WHERE project=? AND seq>? AND seq<=? AND consumed_at=0",
        (now, now + RECEIPT_TTL_SECONDS, now, PROJECT_ID, consumed_seq, due_seq),
    ).rowcount
    expected = due_seq - consumed_seq
    if changed != expected:
        raise RuntimeError(f"consumption range mismatch: expected {expected}, updated {changed}")
    db.execute(
        "UPDATE mail_stats SET consumed=consumed+? WHERE project=?",
        (changed, PROJECT_ID),
    )
    db.executemany(
        "INSERT INTO member_mail_stats(project,member_id,consumed) VALUES(?,?,?) "
        "ON CONFLICT(project,member_id) DO UPDATE SET consumed=consumed+excluded.consumed",
        ((PROJECT_ID, member, count) for member, count in recipients),
    )
    return due_seq


def expire_due(db: sqlite3.Connection, now: int) -> int:
    cursor = db.execute(
        "DELETE FROM mail_messages WHERE id IN (SELECT id FROM mail_messages "
        "WHERE consumed_at>0 AND expires_at>0 AND expires_at<=? "
        "ORDER BY expires_at LIMIT ?)",
        (now, BATCH_SIZE),
    )
    return cursor.rowcount


def database_metrics(db: sqlite3.Connection, db_path: Path) -> tuple[int, int, int, int, int]:
    rows, pending, consumed_with_body = db.execute(
        "SELECT COUNT(*),SUM(CASE WHEN consumed_at=0 THEN 1 ELSE 0 END), "
        "SUM(CASE WHEN consumed_at>0 AND text<>'' THEN 1 ELSE 0 END) "
        "FROM mail_messages WHERE project=?",
        (PROJECT_ID,),
    ).fetchone()
    pages = db.execute("PRAGMA page_count").fetchone()[0]
    wal_path = Path(str(db_path) + "-wal")
    wal_bytes = wal_path.stat().st_size if wal_path.exists() else 0
    return rows or 0, pending or 0, consumed_with_body or 0, pages, wal_bytes


def run(args: argparse.Namespace) -> int:
    root = Path(args.root).expanduser().resolve(strict=True)
    if not root.is_dir():
        raise ValueError("--root must be an existing directory")
    if shutil.disk_usage(root).free < MIN_FREE_BYTES:
        raise OSError("--root must have at least 8 GiB free before the run")

    work_dir: Path | None = None
    db: sqlite3.Connection | None = None
    try:
        work_dir = Path(tempfile.mkdtemp(prefix="team-storage-", dir=root)).resolve(strict=True)
        if os.path.commonpath((str(root), str(work_dir))) != str(root):
            raise RuntimeError("temporary directory escaped --root")
        db_path = work_dir / "capacity.sqlite"
        db = sqlite3.connect(db_path, isolation_level=None)
        db.execute("PRAGMA journal_mode=WAL")
        db.execute("PRAGMA synchronous=FULL")
        db.execute("PRAGMA busy_timeout=5000")
        db.executescript(read_mail_schema())
        db.execute(
            "INSERT INTO mail_stats(project,sent,consumed,center,native) VALUES(?,0,0,0,0)",
            (PROJECT_ID,),
        )

        digest = hashlib.sha256(BODY.encode("ascii")).hexdigest()
        member_ids = [uuid_text(0x200000000000 + idx) for idx in range(20)]
        aliases = [f"member-{idx:02d}" for idx in range(20)]
        platforms = ["codex" if idx % 2 == 0 else "claude" for idx in range(20)]
        batch_limit = min(BATCH_SIZE, max(1, (args.per_day + 23) // 24))
        pending: collections.deque[tuple[int, int]] = collections.deque()
        consumed_seq = 0
        sent_total = 0
        deleted_total = 0
        high_page = 0
        high_wal = 0
        daily: list[dict[str, int | float]] = []
        started = time.perf_counter()
        print("day,sent_total,retained,pending,consumed_receipts,page_high,wal_high_mib,elapsed_sec")

        for day in range(args.days):
            day_started = time.perf_counter()
            day_sent = 0
            for first in range(0, args.per_day, batch_limit):
                batch_count = min(batch_limit, args.per_day - first)
                batch: list[tuple[object, ...]] = []
                source_counts = [0] * 20
                for offset in range(batch_count):
                    index = sent_total + offset
                    seq = index + 1
                    when = created_time(index, args.per_day)
                    sender_index = index % 20
                    target_index = (sender_index + 1) % 20
                    sender = member_ids[sender_index]
                    target = member_ids[target_index]
                    if platforms[sender_index] == platforms[target_index]:
                        raise RuntimeError("alternating platform ring produced a same-platform target")
                    request_id = f"{when}-{uuid_text(seq)}"
                    server_id = uuid_text(seq + 0x100000000000)
                    batch.append(
                        (
                            server_id,
                            PROJECT_ID,
                            seq,
                            sender,
                            target,
                            request_id,
                            f"@{aliases[target_index]}",
                            "center",
                            digest,
                            BODY,
                            "",
                            "QUEUED",
                            when,
                            when,
                            0,
                            0,
                            0,
                        )
                    )
                    source_counts[sender_index] += 1
                    pending.append((seq, when))

                now = batch[-1][12] + 1
                db.execute("BEGIN IMMEDIATE")
                try:
                    db.executemany(INSERT_SQL, batch)
                    db.execute(
                        "UPDATE mail_stats SET sent=sent+?,center=center+? WHERE project=?",
                        (batch_count, batch_count, PROJECT_ID),
                    )
                    db.executemany(
                        "INSERT INTO member_mail_stats(project,member_id,sent,center) VALUES(?,?,?,?) "
                        "ON CONFLICT(project,member_id) DO UPDATE SET "
                        "sent=sent+excluded.sent,center=center+excluded.center",
                        (
                            (PROJECT_ID, member_ids[idx], count, count)
                            for idx, count in enumerate(source_counts)
                            if count
                        ),
                    )
                    consumed_seq = consume_due(db, pending, consumed_seq, now)
                    deleted_total += expire_due(db, now)
                    db.execute("COMMIT")
                except BaseException:
                    db.execute("ROLLBACK")
                    raise

                sent_total += batch_count
                day_sent += batch_count
                _, _, _, pages, wal_bytes = database_metrics(db, db_path)
                high_page = max(high_page, pages)
                high_wal = max(high_wal, wal_bytes)

            # Advance to the exact day boundary so receipts expiring at the end of
            # this simulated day are reclaimed without adding a wall-clock wait.
            now = BASE_TIME + (day + 1) * DAY_SECONDS
            db.execute("BEGIN IMMEDIATE")
            try:
                consumed_seq = consume_due(db, pending, consumed_seq, now)
                deleted_total += expire_due(db, now)
                db.execute("COMMIT")
            except BaseException:
                db.execute("ROLLBACK")
                raise

            retained, pending_count, body_errors, pages, wal_bytes = database_metrics(db, db_path)
            expected_retained = sent_total - deleted_total
            if retained != expected_retained:
                raise RuntimeError(
                    f"row count mismatch on day {day + 1}: expected {expected_retained}, got {retained}"
                )
            if body_errors:
                raise RuntimeError(f"{body_errors} consumed messages retained a body")
            if pending_count != sent_total - consumed_seq:
                raise RuntimeError(
                    f"pending count mismatch on day {day + 1}: "
                    f"expected {sent_total - consumed_seq}, got {pending_count}"
                )
            high_page = max(high_page, pages)
            high_wal = max(high_wal, wal_bytes)
            day_elapsed = time.perf_counter() - day_started
            receipts = retained - pending_count
            daily.append(
                {
                    "page_high": high_page,
                    "wal_high": high_wal,
                    "elapsed": day_elapsed,
                    "retained": retained,
                }
            )
            print(
                f"{day + 1},{sent_total},{retained},{pending_count},{receipts},"
                f"{high_page},{high_wal / (1024 * 1024):.2f},{day_elapsed:.2f}",
                flush=True,
            )

        if args.days >= 4:
            plateau_pages = max(int(d["page_high"]) for d in daily[:3])
            later_pages = max(int(d["page_high"]) for d in daily[3:])
            page_slack = max(16, plateau_pages // 10)
            if later_pages > plateau_pages + page_slack:
                raise RuntimeError(
                    f"page high-water continued growing after retention plateau: "
                    f"day-3={plateau_pages}, later={later_pages}"
                )
            plateau_wal = max(int(d["wal_high"]) for d in daily[:3])
            later_wal = max(int(d["wal_high"]) for d in daily[3:])
            wal_slack = max(4 * 1024 * 1024, plateau_wal // 4)
            if later_wal > plateau_wal + wal_slack:
                raise RuntimeError(
                    f"WAL high-water continued growing after retention plateau: "
                    f"day-3={plateau_wal}, later={later_wal}"
                )

        stats = db.execute(
            "SELECT sent,consumed,center,native FROM mail_stats WHERE project=?", (PROJECT_ID,)
        ).fetchone()
        if stats != (sent_total, consumed_seq, sent_total, 0):
            raise RuntimeError(f"mail statistics mismatch: got {stats}")
        total_elapsed = time.perf_counter() - started
        print(
            f"TOTAL sent={sent_total} consumed={consumed_seq} retained={daily[-1]['retained']} "
            f"deleted={deleted_total} page_high={high_page} "
            f"wal_high_mib={high_wal / (1024 * 1024):.2f} elapsed_sec={total_elapsed:.2f}"
        )
        print("PASS: counts match, consumed rows have no body, and retained storage plateaued.")
        return 0
    finally:
        if db is not None:
            db.close()
        if work_dir is not None and work_dir.exists():
            if root is None or os.path.commonpath((str(root), str(work_dir))) != str(root):
                raise RuntimeError("refusing to clean a path outside --root")
            shutil.rmtree(work_dir)


def main() -> int:
    args = parse_args()
    try:
        return run(args)
    except (OSError, RuntimeError, sqlite3.Error, ValueError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
