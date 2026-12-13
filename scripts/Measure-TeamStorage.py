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
BACKLOG_MESSAGES = 156_000
BACKLOG_BURST = 12_000
RECOVERY_RATE_PER_SECOND = 30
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
    parser.add_argument("--backlog", action="store_true", help="run the 24-hour offline backlog scenario")
    parser.add_argument(
        "--body-bytes", type=int, choices=(2048, 8192), default=2048,
        help="backlog body size (2 KiB or 8192 bytes); only used with --backlog",
    )
    parser.add_argument("--root", required=True, help="existing directory for the private temporary run")
    args = parser.parse_args()
    if not 1 <= args.days <= 30:
        parser.error("--days must be in 1..30")
    if not 1 <= args.per_day <= 156_000:
        parser.error("--per-day must be in 1..156000")
    if not args.backlog and args.body_bytes != 2048:
        parser.error("--body-bytes is only available with --backlog")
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
        "CREATE INDEX IF NOT EXISTS mail_status_active",
        "CREATE INDEX IF NOT EXISTS mail_status_closed",
        "CREATE TABLE IF NOT EXISTS mail_stats",
        "CREATE TABLE IF NOT EXISTS member_mail_stats",
        "CREATE TABLE IF NOT EXISTS mail_late_acks",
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


def expire_due(db: sqlite3.Connection, now: int, limit: int = BATCH_SIZE) -> int:
    cursor = db.execute(
        "DELETE FROM mail_messages WHERE id IN (SELECT id FROM mail_messages "
        "WHERE consumed_at>0 AND expires_at>0 AND expires_at<=? "
        "ORDER BY expires_at LIMIT ?)",
        (now, limit),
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


def run_backlog(args: argparse.Namespace, db: sqlite3.Connection, db_path: Path) -> int:
    body = "x" * args.body_bytes
    digest = hashlib.sha256(body.encode("ascii")).hexdigest()
    member_ids = [uuid_text(0x200000000000 + idx) for idx in range(20)]
    aliases = [f"member-{idx:02d}" for idx in range(20)]
    platforms = ["codex" if idx % 2 == 0 else "claude" for idx in range(20)]
    sent = 0
    verified = 0
    deleted = 0
    page_high = 0
    wal_high = 0
    started = time.perf_counter()

    def observe() -> None:
        nonlocal page_high, wal_high
        _, _, _, pages, wal_bytes = database_metrics(db, db_path)
        page_high = max(page_high, pages)
        wal_high = max(wal_high, wal_bytes)

    def insert_range(first_seq: int, count: int, when_for_index: object) -> float:
        nonlocal sent
        phase_started = time.perf_counter()
        for start in range(first_seq, first_seq + count, BATCH_SIZE):
            batch_count = min(BATCH_SIZE, first_seq + count - start)
            rows: list[tuple[object, ...]] = []
            sender_counts = [0] * 20
            for offset in range(batch_count):
                seq = start + offset
                when = when_for_index(seq - first_seq)  # type: ignore[operator]
                sender_index = (seq - 1) % 20
                target_index = (sender_index + 1) % 20
                if platforms[sender_index] == platforms[target_index]:
                    raise RuntimeError("alternating platform ring produced a same-platform target")
                rows.append(
                    (
                        uuid_text(seq + 0x100000000000),
                        PROJECT_ID,
                        seq,
                        member_ids[sender_index],
                        member_ids[target_index],
                        f"{when}-{uuid_text(seq)}",
                        f"@{aliases[target_index]}",
                        "center",
                        digest,
                        body,
                        "",
                        "QUEUED",
                        when,
                        when,
                        0,
                        0,
                        0,
                    )
                )
                sender_counts[sender_index] += 1
            db.execute("BEGIN IMMEDIATE")
            try:
                db.executemany(INSERT_SQL, rows)
                db.execute(
                    "UPDATE mail_stats SET sent=sent+?,center=center+? WHERE project=?",
                    (batch_count, batch_count, PROJECT_ID),
                )
                db.executemany(
                    "INSERT INTO member_mail_stats(project,member_id,sent,center) VALUES(?,?,?,?) "
                    "ON CONFLICT(project,member_id) DO UPDATE SET "
                    "sent=sent+excluded.sent,center=center+excluded.center",
                    (
                        (PROJECT_ID, member_ids[idx], n, n)
                        for idx, n in enumerate(sender_counts)
                        if n
                    ),
                )
                db.execute("COMMIT")
            except BaseException:
                db.execute("ROLLBACK")
                raise
            sent += batch_count
            observe()
        return time.perf_counter() - phase_started

    print("phase,sent,verified,pending,receipts,page_high,wal_high_mib,wall_sec")
    base_send_sec = insert_range(
        1,
        BACKLOG_MESSAGES,
        lambda index: BASE_TIME + index * DAY_SECONDS // BACKLOG_MESSAGES,
    )
    retained, pending, body_errors, _, _ = database_metrics(db, db_path)
    if retained != BACKLOG_MESSAGES or pending != BACKLOG_MESSAGES or body_errors:
        raise RuntimeError("offline 24-hour queue did not retain all base messages")
    print(
        f"offline-24h,{sent},{verified},{pending},0,{page_high},"
        f"{wal_high / (1024 * 1024):.2f},{base_send_sec:.2f}",
        flush=True,
    )

    burst_start = BASE_TIME + DAY_SECONDS
    burst_send_sec = insert_range(
        sent + 1,
        BACKLOG_BURST,
        lambda index: burst_start + index // 20,
    )
    retained, pending, body_errors, _, _ = database_metrics(db, db_path)
    expected_sent = BACKLOG_MESSAGES + BACKLOG_BURST
    if retained != expected_sent or pending != expected_sent or body_errors:
        raise RuntimeError("12,000-message burst was not fully queued")
    print(
        f"burst-10m,{sent},{verified},{pending},0,{page_high},"
        f"{wal_high / (1024 * 1024):.2f},{burst_send_sec:.2f}",
        flush=True,
    )

    recovery_start = burst_start + 600
    recovery_started = time.perf_counter()
    cursor_seq = 0
    while cursor_seq < expected_sent:
        records = db.execute(
            "SELECT id,seq,target_id,digest,text,state FROM mail_messages "
            "WHERE project=? AND seq>? ORDER BY seq LIMIT ?",
            (PROJECT_ID, cursor_seq, BATCH_SIZE),
        ).fetchall()
        if not records:
            raise RuntimeError(f"recovery stopped at sequence {cursor_seq}")
        member_receipts: dict[str, int] = {}
        db.execute("BEGIN IMMEDIATE")
        try:
            for message_id, seq, target_id, stored_digest, text, state in records:
                if seq != cursor_seq + 1 or state != "QUEUED":
                    raise RuntimeError(f"unexpected recovery row at sequence {seq}")
                payload = text.encode("ascii")
                if len(payload) != args.body_bytes or hashlib.sha256(payload).hexdigest() != stored_digest:
                    raise RuntimeError(f"body verification failed at sequence {seq}")
                receipt_time = recovery_start + verified // RECOVERY_RATE_PER_SECOND
                claimed = db.execute(
                    "UPDATE mail_messages SET state='CLAIMED',claim_until=?,updated_at=? "
                    "WHERE id=? AND state='QUEUED'",
                    (receipt_time + 300, receipt_time, message_id),
                ).rowcount
                if claimed != 1:
                    raise RuntimeError(f"message {seq} was not claimable exactly once")
                consumed = db.execute(
                    "UPDATE mail_messages SET state='ACKED',text='',consumed_at=?,expires_at=?, "
                    "claim_until=0,updated_at=? WHERE id=? AND state='CLAIMED' AND consumed_at=0",
                    (receipt_time, receipt_time + RECEIPT_TTL_SECONDS, receipt_time, message_id),
                ).rowcount
                if consumed != 1:
                    raise RuntimeError(f"message {seq} was not consumed exactly once")
                member_receipts[target_id] = member_receipts.get(target_id, 0) + 1
                verified += 1
                cursor_seq = seq
            db.execute(
                "UPDATE mail_stats SET consumed=consumed+? WHERE project=?",
                (len(records), PROJECT_ID),
            )
            db.executemany(
                "INSERT INTO member_mail_stats(project,member_id,consumed) VALUES(?,?,?) "
                "ON CONFLICT(project,member_id) DO UPDATE SET consumed=consumed+excluded.consumed",
                ((PROJECT_ID, member, count) for member, count in member_receipts.items()),
            )
            db.execute("COMMIT")
        except BaseException:
            db.execute("ROLLBACK")
            raise
        observe()
    recovery_sec = time.perf_counter() - recovery_started
    retained, pending, body_errors, _, _ = database_metrics(db, db_path)
    if verified != expected_sent or retained != expected_sent or pending != 0 or body_errors:
        raise RuntimeError(
            f"recovery verification failed: verified={verified}, retained={retained}, "
            f"pending={pending}, consumed-body-rows={body_errors}"
        )
    stats = db.execute(
        "SELECT sent,consumed,center,native FROM mail_stats WHERE project=?", (PROJECT_ID,)
    ).fetchone()
    if stats != (expected_sent, expected_sent, expected_sent, 0):
        raise RuntimeError(f"backlog totals mismatch: got {stats}")
    print(
        f"recovered,{sent},{verified},{pending},{retained},{page_high},"
        f"{wal_high / (1024 * 1024):.2f},{recovery_sec:.2f}",
        flush=True,
    )

    max_expiry = db.execute(
        "SELECT MAX(expires_at) FROM mail_messages WHERE project=?", (PROJECT_ID,)
    ).fetchone()[0]
    cleanup_started = time.perf_counter()
    cleanup_batches = 0
    while True:
        db.execute("BEGIN IMMEDIATE")
        try:
            db.execute(
                "DELETE FROM mail_late_acks WHERE message_id IN (SELECT id FROM mail_messages "
                "WHERE expires_at>0 AND expires_at<=? AND (consumed_at>0 OR state='CLOSED_UNKNOWN') "
                "ORDER BY expires_at LIMIT ?)",
                (max_expiry, BATCH_SIZE),
            )
            deleted_batch = expire_due(db, max_expiry, limit=BATCH_SIZE)
            db.execute("COMMIT")
        except BaseException:
            db.execute("ROLLBACK")
            raise
        if not deleted_batch:
            break
        deleted += deleted_batch
        cleanup_batches += 1
        observe()
    cleanup_sec = time.perf_counter() - cleanup_started
    retained, pending, body_errors, _, _ = database_metrics(db, db_path)
    if deleted != expected_sent or retained != 0 or pending != 0 or body_errors:
        raise RuntimeError(
            f"receipt cleanup mismatch: deleted={deleted}, retained={retained}, "
            f"pending={pending}, consumed-body-rows={body_errors}"
        )
    print(
        f"expired,{sent},{verified},{pending},{retained},{page_high},"
        f"{wal_high / (1024 * 1024):.2f},{cleanup_sec:.2f}",
        flush=True,
    )
    print(
        f"TOTAL queued={sent} verified={verified} consumed={expected_sent} "
        f"deleted={deleted} cleanup_batches={cleanup_batches} page_high={page_high} "
        f"wal_high_mib={wal_high / (1024 * 1024):.2f} wall_sec={time.perf_counter() - started:.2f} "
        f"simulated_recovery_sec={(expected_sent + RECOVERY_RATE_PER_SECOND - 1) // RECOVERY_RATE_PER_SECOND} "
        f"simulated_receipt_ttl_sec={RECEIPT_TTL_SECONDS}"
    )
    print("PASS: capacity-only SQLite simulation; this is not Go online throughput or native-client delivery evidence.")
    return 0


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

        if args.backlog:
            return run_backlog(args, db, db_path)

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
